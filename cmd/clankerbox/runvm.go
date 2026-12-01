package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// The VM machinery. runVM starts vmgate and QEMU for one run and waits for
// the guest to finish. The guest signals completion by writing its exit code
// through the 9p run channel; that is only a cue — the host then lets the
// guest's own poweroff (ACPI S5) bring QEMU down, intervening with SIGTERM
// only if the guest stalls.

// exitGrace bounds how long the exitcode arm waits for QEMU to exit on its
// own (guest poweroff → ACPI S5) before stopQEMU intervenes. systemd
// shutdown under TCG takes seconds; the fast path returns as soon as
// waitCh fires, so this is a ceiling, not an added delay on healthy runs.
const exitGrace = 10 * time.Second

// killGrace bounds stopQEMU's SIGTERM→SIGKILL escalation, and stacks on
// top of exitGrace in the worst case (guest stalls, then qemu ignores
// SIGTERM): a stuck run is reaped within exitGrace+killGrace.
const killGrace = 5 * time.Second

type runOpts struct {
	Artifacts  *artifacts
	Config     *Config
	Paths      *runPaths
	WorkDir    string // exported at /shared
	EnvName    string
	Accelerate string // kvm or tcg
	DiskFormat string // qcow2 (persistent env) or raw (ephemeral scratch)
}

func runVM(ctx context.Context, o *runOpts, log *slog.Logger) (int, error) {
	if err := prepareUpper(o); err != nil {
		return 0, err
	}

	// The NIC: a socketpair whose child end becomes fd 3 in QEMU
	// (-netdev stream,addr.type=fd). No filesystem socket, no races.
	guestConn, childEnd, err := openNetLink(o)
	if err != nil {
		return 0, err
	}

	cmd, err := startQEMU(o, childEnd != nil, childEnd)
	if err != nil {
		if childEnd != nil {
			childEnd.Close()
		}
		if guestConn != nil {
			guestConn.Close()
		}
		return 0, err
	}
	childEnd.Close() // QEMU has its own copy; ours must go so EOF works.
	if guestConn != nil {
		defer guestConn.Close() // after runCtx cancel: vmgate must not keep the pipe
	}

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	if guestConn != nil {
		go func() {
			err := serveVMGate(runCtx, o.Config, guestConn, log)
			if err != nil && !errors.Is(err, context.Canceled) {
				log.Error("vmgate", "err", err)
			}
		}()
	}

	// Exactly ONE cmd.Wait() for this process; everything else talks to it
	// through waitCh. Two concurrent Waits race on ProcessState (and one
	// loses the wait itself). Every arm of the run select — AND its nested
	// waits — must consume waitCh, on pain of a hung reap.
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	codeCh := make(chan int, 1)
	go func() { watchExitcode(runCtx, o.Paths.Exitcode, codeCh) }()

	// Three ways the run ends: the guest reports its exit code (normal
	// poweroff included — the exitcode write precedes it); QEMU dies on
	// its own (crash, -no-reboot on panic, Ctrl-A x); or the CLI itself
	// is interrupted (kill, or Ctrl-C when stdin is not a TTY and the
	// terminal is not raw → ctx cancel).
	select {
	case code := <-codeCh:
		// The guest has synced and is powering off. ACPI is on, so its
		// poweroff is an S5 sleep request and the microvm machine exits
		// QEMU by itself — waitCh fires with the guest's own shutdown
		// umount writes already on disk. Give it that room; an immediate
		// SIGTERM here raced the umount — every upper came home
		// not-clean-flagged, and on journal-less uppers the cut writes
		// corrupted the filesystem.
		grace := time.NewTimer(exitGrace)
		defer grace.Stop()
		select {
		case <-waitCh:
			// QEMU exited on its own; its error is moot — the exitcode
			// file already tells us how the run ended.
		case <-ctx.Done():
			stopQEMU(cmd, waitCh)
		case <-grace.C:
			stopQEMU(cmd, waitCh)
		}
		return code, nil
	case err := <-waitCh:
		// QEMU is gone. The exitcode file may still have landed first
		// (9p writes are host-side synchronous), so ask it before
		// declaring the run incomplete.
		if c, ok := readExitcode(o.Paths.Exitcode); ok {
			return c, nil
		}
		if err != nil {
			return 0, fmt.Errorf("qemu exited without completing the run (see the log above): %w", err)
		}
		return 0, errors.New("qemu exited without completing the run (crash, or Ctrl-A x from inside the terminal)")
	case <-ctx.Done():
		stopQEMU(cmd, waitCh)
		if c, ok := readExitcode(o.Paths.Exitcode); ok {
			return c, nil // the guest finished just as we were killed
		}
		return 0, errors.New("run interrupted before the guest finished")
	}
}

// prepareUpper owns the writable upper's lifecycle: ephemeral runs get a
// sparse raw file the guest formats on first boot; envs get a qcow2.
func prepareUpper(o *runOpts) error {
	if o.DiskFormat != "qcow2" {
		if err := makeSparseFile(o.Paths.Disk, o.Config.Disk); err != nil {
			return fmt.Errorf("disk: %w", err)
		}
		return nil
	}
	return createEnvDisk(o.EnvName, o.Config.Disk)
}

// openNetLink returns (nil, nil, nil) when the run has no network. The
// *os.File goes to QEMU via ExtraFiles; the net.Conn stays here for vmgate.
func openNetLink(o *runOpts) (net.Conn, *os.File, error) {
	vpn := o.Config.Network.vpnPath()
	if vpn == "" {
		return nil, nil, nil
	}
	if !fileExists(vpn) {
		return nil, nil, fmt.Errorf("vpn conf %s not found: point [network] vpn at a wg-quick config, or set network.disable = true", vpn)
	}
	if err := o.Config.Network.validate(); err != nil {
		return nil, nil, err
	}
	return socketpair()
}

func startQEMU(o *runOpts, withNet bool, childEnd *os.File) (*exec.Cmd, error) {
	cmd := exec.Command("qemu-system-x86_64", qemuArgs(o, withNet)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if childEnd != nil {
		cmd.ExtraFiles = []*os.File{childEnd} // lands as fd 3
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start qemu: %w", err)
	}
	return cmd, nil
}

func qemuArgs(o *runOpts, withNet bool) []string {
	// Machine flags depend on the accelerator:
	//  - KVM: pit/pic OFF — the pv clock is the
	//    timer source and leaving the legacy chips on mangles clocksource
	//    setup.
	//  - TCG: pit/pic ON — there is no pv clock, and with no timer
	//    reference the kernel cannot calibrate a clocksource and hangs in
	//    early boot (observed: silent freeze at "Marking TSC unstable").
	// acpi stays ON for both accelerators: with pic=off the kernel can
	// only discover the ioapic from the microvm machine's ACPI tables
	// (MADT), and without it virtio-mmio IRQs never route — observed as a
	// silent hang right after "Run /init" on a real KVM host. TCG masked
	// this because pic=on gives the kernel a legacy 8259 with no tables
	// at all. With direct kernel boot the microvm machine also appends
	// the correct virtio_mmio.device= parameters to the kernel command
	// line itself (transports live at 0xfeb00000, 512-byte windows, IRQs
	// from 5). Hand-rolling these is both redundant and dangerous — wrong
	// addresses register phantom devices — and the kernel config forces
	// VIRTIO_MMIO_CMDLINE_DEVICES=y so it parses them.
	machine := "microvm,pit=off,pic=off"
	if o.Accelerate != "kvm" {
		machine = "microvm,pit=on,pic=on"
	}
	format := o.DiskFormat
	if format == "" {
		format = "raw"
	}
	cpu := "max"
	if o.Accelerate == "kvm" {
		cpu = "host"
	}
	args := []string{
		"-machine", machine,
		"-accel", o.Accelerate,
		"-m", o.Config.Memory,
		"-smp", strconv.Itoa(o.Config.SMP),
		"-cpu", cpu,
		"-kernel", o.Artifacts.Kernel,
		"-initrd", o.Artifacts.Initrd,
		"-append", "earlyprintk=ttyS0 console=ttyS0 net.ifnames=0 reboot=triple panic=1",
		// panic=1: with the default panic_timeout=0 the kernel loops
		// forever after a panic — QEMU never exits and the CLI hangs.
		// Rebooting after 1 s lets the triple fault + -no-reboot turn
		// any panic into a QEMU exit surfaced on waitCh. Normal exit is
		// a guest poweroff through ACPI S5 (needs acpi on);
		// reboot=triple + -no-reboot is the backstop for everything
		// else (panics, guest-initiated reboots).
		"-no-reboot",
		"-drive", fmt.Sprintf("file=%s,format=raw,if=none,id=rootdisk,readonly=on", o.Artifacts.Rootfs),
		"-device", "virtio-blk-device,drive=rootdisk",
		// writethrough: qemu hands every virtio-blk write to the host
		// kernel immediately. The host page cache survives killing
		// qemu; qemu's own writeback cache does not (observed: guest
		// writes vanished when teardown followed the exitcode file by
		// 150 ms). The guest also syncs before signaling, so the two
		// flushes bracket the handoff.
		"-drive", fmt.Sprintf("file=%s,format=%s,if=none,id=upper,cache=writethrough", o.Paths.Disk, format),
		"-device", "virtio-blk-device,drive=upper",
		// workdir at /shared, run channel at /run/clankerbox
		"-fsdev", fmt.Sprintf("local,id=fs_shared,path=%s,security_model=none", o.WorkDir),
		"-device", "virtio-9p-device,fsdev=fs_shared,mount_tag=shared",
		"-fsdev", fmt.Sprintf("local,id=fs_run,path=%s,security_model=none", o.Paths.Dir),
		"-device", "virtio-9p-device,fsdev=fs_run,mount_tag=clankerbox",
		// The console: stdio with QEMU's own Ctrl-A multiplexer instead
		// of -nographic (which is the same wiring but signal=on: QEMU
		// catches Ctrl-C and quits instantly — muscle-memory Ctrl-C
		// killed the VM). signal=off makes Ctrl-C an ordinary 0x03 byte
		// on the guest console, SIGINTing the guest's foreground
		// command. Inside the terminal: Ctrl-A c switches to the
		// monitor (info status, quit… — microvm has no power button, so
		// system_powerdown is a no-op), Ctrl-A x quits QEMU (surfaces
		// through waitCh), Ctrl-A a sends a literal ^A.
		"-display", "none",
		"-chardev", "stdio,id=console0,mux=on,signal=off",
		"-serial", "chardev:console0",
		"-monitor", "chardev:console0",
	}
	if withNet {
		// fd 3 is the socketpair end handed through ExtraFiles.
		args = append(args,
			"-netdev", "stream,id=vnet,server=off,addr.type=fd,addr.str=3",
			"-device", "virtio-net-device,netdev=vnet",
		)
	}
	return args
}

// kvmUsable probes for real RW access, not just existence.
func kvmUsable() bool {
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		return false
	}
	f.Close()
	return true
}

func serveVMGate(ctx context.Context, cfg *Config, conn net.Conn, log *slog.Logger) error {
	return vmgateServe(ctx, conn, vmgateConfig(cfg), log)
}

func socketpair() (net.Conn, *os.File, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("socketpair: %w", err)
	}
	parent := os.NewFile(uintptr(fds[0]), "vmnet-parent")
	defer parent.Close() // net.FileConn dups it
	conn, err := net.FileConn(parent)
	if err != nil {
		syscall.Close(fds[1])
		return nil, nil, err
	}
	child := os.NewFile(uintptr(fds[1]), "vmnet-child") // into ExtraFiles
	return conn, child, nil
}

// watchExitcode polls for the guest's exitcode file; 9p writes land on the
// host immediately, so a short poll is enough and beats plumbing a signal.
func watchExitcode(ctx context.Context, path string, out chan<- int) {
	t := time.NewTicker(150 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c, ok := readExitcode(path); ok {
				select {
				case out <- c:
				default:
				}
				return
			}
		}
	}
}

func readExitcode(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	c, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0, false
	}
	return c, true
}

// stopQEMU SIGTERMs qemu and consumes the waitCh result (so the reap
// stays with the single waiter); escalates to SIGKILL past killGrace.
func stopQEMU(cmd *exec.Cmd, waitCh <-chan error) {
	_ = cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-waitCh:
	case <-time.After(killGrace):
		_ = cmd.Process.Kill()
		<-waitCh
	}
}

func makeSparseFile(path, size string) error {
	n, err := parseSize(size)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Truncate(n)
}

// parseSize accepts qemu-style sizes: T/G/M suffixes, bare number = bytes.
func parseSize(s string) (int64, error) {
	s = strings.TrimSpace(strings.ToUpper(s))
	mult := int64(1)
	switch {
	case strings.HasSuffix(s, "T"):
		mult = 1 << 40
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "G"):
		mult = 1 << 30
		s = s[:len(s)-1]
	case strings.HasSuffix(s, "M"):
		mult = 1 << 20
		s = s[:len(s)-1]
	}
	v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil || v <= 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return v * mult, nil
}
