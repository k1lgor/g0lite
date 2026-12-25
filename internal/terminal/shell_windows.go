//go:build windows

package terminal

import (
	"encoding/base64"
	"fmt"
	"io"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	scriptExt = ".ps1"
	eol       = "\r\n"

	createUnicodeEnvironment   = 0x00000400
	extendedStartupInfoPresent = 0x00080000
)

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	procCreatePseudoCheck   = kernel32.NewProc("CreatePseudoConsole")
	procClosePseudoCheck    = kernel32.NewProc("ClosePseudoConsole")
	procUpdateProcAttribute = kernel32.NewProc("UpdateProcThreadAttribute")
	procCancelIoEx          = kernel32.NewProc("CancelIoEx")
)

// pipeNameFor derives the dispatcher pipe name from the session marker,
// "[a0:<hex>:".
func pipeNameFor(marker string) string {
	hex := strings.TrimSuffix(strings.TrimPrefix(marker, "[a0:"), ":")
	if hex == "" {
		hex = "default"
	}
	return "g0lite-" + hex
}

func psQuote(s string) string {
	return strings.ReplaceAll(s, "'", "''")
}

func encodeCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, len(u)*2)
	for i, c := range u {
		b[2*i] = byte(c)
		b[2*i+1] = byte(c >> 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// defaultSpawn returns PowerShell running a small dispatcher script. The
// dispatcher accepts script paths over a named pipe (so commands are never
// echoed by the console), dot-sources each one in the same session, and writes
// the marker with the exit code on the console when it ends. Interactive input
// still goes through the pseudo console, so programs can read the console.
func defaultSpawn(marker string) SpawnSpec {
	pipeName := pipeNameFor(marker)
	script := fmt.Sprintf(`
$ErrorActionPreference = 'Continue'
$name = '%s'
$marker = '%s'
$pipe = New-Object System.IO.Pipes.NamedPipeServerStream($name, [System.IO.Pipes.PipeDirection]::In, 1, [System.IO.Pipes.PipeTransmissionMode]::Byte, [System.IO.Pipes.PipeOptions]::None)
$pipe.WaitForConnection()
$reader = New-Object System.IO.StreamReader($pipe)
[Console]::Out.Write($marker + '0]')
while ($true) {
    $line = $reader.ReadLine()
    if ($null -eq $line) { break }
    if ($line -eq '') { continue }
    $global:__a0_ok = $true
    $global:LASTEXITCODE = 0
    $c = 0
    try {
        . $line
        $ok = $global:__a0_ok
        $lec = $LASTEXITCODE
        if (-not $ok) { if ($lec) { $c = $lec } else { $c = 1 } }
    } catch {
        Write-Error $_
        $c = 1
    }
    [Console]::Out.Write($marker + $c + ']')
}
`, psQuote(pipeName), psQuote(marker))
	return SpawnSpec{
		Argv: []string{"powershell.exe", "-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-EncodedCommand", encodeCommand(script)},
	}
}

func scriptBytes(command string) []byte {
	// UTF-8 with BOM, so Windows PowerShell 5.1 reads non-ASCII commands correctly.
	// The trailer records whether the script's last command succeeded, since
	// $? after dot-sourcing only tells that dot-sourcing itself ran.
	trailer := "\r\n$global:__a0_ok = $?\r\n"
	out := make([]byte, 0, 3+len(command)+len(trailer))
	out = append(out, 0xEF, 0xBB, 0xBF)
	out = append(out, command...)
	out = append(out, trailer...)
	return out
}

func dotSourceCommand(path string) string {
	return ". '" + psQuote(path) + "'"
}

// echoExpectation returns the console echo expected for plain text input on
// Windows: Enter is echoed as CRLF after the CR that was written. Input with
// control keys is left alone, as raw-mode readers do not echo it.
func echoExpectation(text string) string {
	norm := normalizeInput([]byte(text))
	if len(norm) == 0 {
		return ""
	}
	for _, b := range norm {
		if (b < 0x20 && b != '\r') || b == 0x7f {
			return ""
		}
	}
	var out strings.Builder
	for _, b := range norm {
		if b == '\r' {
			out.WriteString("\r\n")
		} else {
			out.WriteByte(b)
		}
	}
	return out.String()
}

func buildEnvBlock(env map[string]string) []uint16 {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		return strings.ToLower(keys[i]) < strings.ToLower(keys[j])
	})
	var out []uint16
	for _, k := range keys {
		out = append(out, utf16.Encode([]rune(k+"="+env[k]))...)
		out = append(out, 0)
	}
	out = append(out, 0)
	return out
}

type platformShell struct {
	hpc     windows.Handle
	ourIn   windows.Handle
	ourOut  windows.Handle
	process windows.Handle
	pipe    windows.Handle
	job     windows.Handle
	pid     uint32

	exitCh chan int
	exitMu sync.Mutex
	code   *int

	writeMu sync.Mutex
	closed  atomic.Bool
	done    chan struct{}
}

// newKillJob creates a job object whose processes are terminated when the last
// handle closes, so shells and what they start never outlive g0lite. It
// returns 0 when job objects are unavailable.
func newKillJob() windows.Handle {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil || job == 0 {
		return 0
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		_ = windows.CloseHandle(job)
		return 0
	}
	return job
}

func startPlatformShell(spec SpawnSpec, marker string, isDefault bool, onData func([]byte)) (*platformShell, error) {
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return nil, fmt.Errorf("terminal: spawn has no command")
	}
	for _, proc := range []*windows.LazyProc{procCreatePseudoCheck, procClosePseudoCheck, procUpdateProcAttribute} {
		if err := proc.Find(); err != nil {
			return nil, fmt.Errorf("terminal: pseudo console unavailable: %w", err)
		}
	}

	var ptyIn, ourIn windows.Handle
	if err := windows.CreatePipe(&ptyIn, &ourIn, nil, 0); err != nil {
		return nil, fmt.Errorf("terminal: create input pipe: %w", err)
	}
	var ourOut, ptyOut windows.Handle
	if err := windows.CreatePipe(&ourOut, &ptyOut, nil, 0); err != nil {
		_ = windows.CloseHandle(ptyIn)
		_ = windows.CloseHandle(ourIn)
		return nil, fmt.Errorf("terminal: create output pipe: %w", err)
	}
	fail := func(format string, args ...any) (*platformShell, error) {
		_ = windows.CloseHandle(ourIn)
		_ = windows.CloseHandle(ourOut)
		return nil, fmt.Errorf(format, args...)
	}

	var hpc windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: 80, Y: 25}, ptyIn, ptyOut, 0, &hpc); err != nil {
		_ = windows.CloseHandle(ptyIn)
		_ = windows.CloseHandle(ptyOut)
		return fail("terminal: CreatePseudoConsole failed: %v", err)
	}
	// The PTY ends of the pipes stay open until the child process is created
	// (per the ConPTY contract), then are closed in this process.
	closePipes := func() {
		if ptyIn != 0 {
			_ = windows.CloseHandle(ptyIn)
			ptyIn = 0
		}
		if ptyOut != 0 {
			_ = windows.CloseHandle(ptyOut)
			ptyOut = 0
		}
	}
	closePC := func() {
		closePipes()
		if hpc != 0 {
			windows.ClosePseudoConsole(hpc)
			hpc = 0
		}
	}

	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		closePC()
		return fail("terminal: attribute list: %w", err)
	}
	defer attrs.Delete()
	// PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE takes the HPCON value itself,
	// not its address; passing it as a syscall argument keeps vet happy.
	r1, _, e1 := procUpdateProcAttribute.Call(
		uintptr(unsafe.Pointer(attrs.List())),
		0,
		uintptr(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE),
		uintptr(hpc),
		unsafe.Sizeof(hpc),
		0,
		0,
	)
	if r1 == 0 {
		closePC()
		return fail("terminal: UpdateProcThreadAttribute failed: %v", e1)
	}

	si := windows.StartupInfoEx{
		StartupInfo:             windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{}))},
		ProcThreadAttributeList: attrs.List(),
	}
	// Without this the child may inherit the host process's standard handles
	// instead of using the pseudo console's.
	si.Flags |= windows.STARTF_USESTDHANDLES

	cmdline, err := windows.UTF16FromString(windows.ComposeCommandLine(spec.Argv))
	if err != nil {
		closePC()
		return fail("terminal: command line: %w", err)
	}
	var envBlock []uint16
	var envPtr *uint16
	if spec.Env != nil {
		envBlock = buildEnvBlock(spec.Env)
		envPtr = &envBlock[0]
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(
		nil,
		&cmdline[0],
		nil, nil,
		false,
		createUnicodeEnvironment|extendedStartupInfoPresent,
		envPtr,
		nil,
		&si.StartupInfo,
		&pi,
	)
	runtime.KeepAlive(cmdline)
	runtime.KeepAlive(envBlock)
	runtime.KeepAlive(attrs)
	closePipes()
	if err != nil {
		closePC()
		return fail("terminal: CreateProcess failed: %v", err)
	}
	_ = windows.CloseHandle(pi.Thread)
	job := newKillJob()
	if job != 0 {
		if err := windows.AssignProcessToJobObject(job, pi.Process); err != nil {
			_ = windows.CloseHandle(job)
			job = 0
		}
	}

	p := &platformShell{
		hpc:     hpc,
		ourIn:   ourIn,
		ourOut:  ourOut,
		process: pi.Process,
		job:     job,
		pid:     pi.ProcessId,
		exitCh:  make(chan int, 1),
		done:    make(chan struct{}),
	}
	go p.waitProcess()

	if isDefault {
		// Connect to the dispatcher's named pipe; the script waits for this
		// before printing its first marker, so retry until it exists.
		pipePath, _ := windows.UTF16PtrFromString(`\\.\pipe\` + pipeNameFor(marker))
		deadline := time.Now().Add(20 * time.Second)
		for {
			h, cerr := windows.CreateFile(pipePath, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING, 0, 0)
			if cerr == nil {
				p.pipe = h
				break
			}
			if _, ex := p.exited(); ex {
				closePC()
				p.releaseProcess(false)
				return fail("terminal: shell exited before it accepted commands")
			}
			if time.Now().After(deadline) {
				closePC()
				p.releaseProcess(true)
				return fail("terminal: timed out connecting to shell: %v", cerr)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	go p.readLoop(onData)
	return p, nil
}

func (p *platformShell) waitProcess() {
	event, err := windows.WaitForSingleObject(p.process, windows.INFINITE)
	code := -1
	if err == nil && event == windows.WAIT_OBJECT_0 {
		var c uint32
		if err := windows.GetExitCodeProcess(p.process, &c); err == nil {
			code = int(c)
		}
	}
	p.exitCh <- code
}

func (p *platformShell) exited() (int, bool) {
	p.exitMu.Lock()
	defer p.exitMu.Unlock()
	if p.code != nil {
		return *p.code, true
	}
	select {
	case c := <-p.exitCh:
		p.code = &c
		return c, true
	default:
		return 0, false
	}
}

func (p *platformShell) readLoop(onData func([]byte)) {
	defer close(p.done)
	buf := make([]byte, 65536)
	for {
		var n uint32
		err := windows.ReadFile(p.ourOut, buf, &n, nil)
		if n > 0 {
			onData(buf[:n])
		}
		if err != nil || n == 0 {
			return
		}
	}
}

// normalizeInput turns line feeds into carriage returns (Enter in ConPTY),
// collapsing CRLF to a single CR.
func normalizeInput(data []byte) []byte {
	out := make([]byte, 0, len(data))
	for i := 0; i < len(data); i++ {
		if data[i] == '\r' && i+1 < len(data) && data[i+1] == '\n' {
			continue
		}
		if data[i] == '\n' {
			out = append(out, '\r')
			continue
		}
		out = append(out, data[i])
	}
	return out
}

func writeHandle(h windows.Handle, data []byte) error {
	for len(data) > 0 {
		var n uint32
		if err := windows.WriteFile(h, data, &n, nil); err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

// runScript sends a script file path to the shell dispatcher over the named
// pipe (falling back to typing a dot-source line for a custom spawn).
func (p *platformShell) runScript(path string) error {
	if p.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	if p.pipe != 0 {
		return writeHandle(p.pipe, []byte(path+"\n"))
	}
	return writeHandle(p.ourIn, normalizeInput([]byte(dotSourceCommand(path)+eol)))
}

func (p *platformShell) write(data []byte) error {
	if p.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	data = normalizeInput(data)
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.closed.Load() {
		return fmt.Errorf("write: bad file descriptor")
	}
	return writeHandle(p.ourIn, data)
}

func (p *platformShell) close() {
	if p.closed.Swap(true) {
		return
	}
	p.writeMu.Lock()
	if p.pipe != 0 {
		_ = windows.CloseHandle(p.pipe)
		p.pipe = 0
	}
	if p.ourIn != 0 {
		_ = windows.CloseHandle(p.ourIn)
		p.ourIn = 0
	}
	p.writeMu.Unlock()
	// Closing the pseudo console hangs up the attached console host and closes
	// the PTY ends of the pipes.
	if p.hpc != 0 {
		if err := procClosePseudoCheck.Find(); err == nil {
			windows.ClosePseudoConsole(p.hpc)
		}
		p.hpc = 0
	}
	exited := func() bool { _, ok := p.exited(); return ok }
	deadline := time.Now().Add(500 * time.Millisecond)
	for !exited() && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if !exited() {
		if p.job != 0 {
			_ = windows.TerminateJobObject(p.job, 1)
		} else {
			_ = windows.TerminateProcess(p.process, 1)
		}
		deadline = time.Now().Add(500 * time.Millisecond)
		for !exited() && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
	}
	if p.job != 0 {
		// Also end descendants the shell left behind, such as detached helpers.
		_ = windows.TerminateJobObject(p.job, 1)
	}
	select {
	case <-p.done:
	case <-time.After(500 * time.Millisecond):
		// Unblock ReadFile if the output pipe is still held open.
		if p.ourOut != 0 && procCancelIoEx.Find() == nil {
			procCancelIoEx.Call(uintptr(p.ourOut), 0)
		}
		select {
		case <-p.done:
		case <-time.After(500 * time.Millisecond):
		}
	}
	p.releaseProcess(false)
}

// releaseProcess closes the shell's process and job handles. With kill true
// it also terminates them first. Closing the job alone kills its processes
// because the job holds JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE.
func (p *platformShell) releaseProcess(kill bool) {
	if kill && p.job == 0 && p.process != 0 {
		_ = windows.TerminateProcess(p.process, 1)
	}
	if p.ourOut != 0 {
		_ = windows.CloseHandle(p.ourOut)
		p.ourOut = 0
	}
	if p.process != 0 {
		if _, ok := p.exited(); ok || kill {
			_ = windows.CloseHandle(p.process)
			p.process = 0
		}
	}
	if p.job != 0 {
		if kill {
			_ = windows.TerminateJobObject(p.job, 1)
		}
		_ = windows.CloseHandle(p.job)
		p.job = 0
	}
}
