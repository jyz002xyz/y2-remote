//go:build windows

package ipc

import (
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// IPC v1 over named pipes (docs/HELPER-WINDOWS.md section 2).
//
// The helper creates its pipe (ListenPipe) with FILE_FLAG_FIRST_PIPE_INSTANCE (creation fails if anyone else created
// the name first), PIPE_REJECT_REMOTE_CLIENTS, at most pipeMaxInstances instances and an explicit DACL (PipeSDDL:
// SYSTEM and the gateway service SID only) and owner (its own user). It always keeps one instance waiting for the next
// client, so the name is never released while the listener is open (another account cannot create it in between). It
// accepts a client only if the client runs as the allowed SID (read from the client's token by impersonation,
// checkClientUser).
// The gateway connects (DialPipe) with SECURITY_IDENTIFICATION (the helper cannot impersonate it) and accepts the
// server only if the pipe is owned by the expected account (SYSTEM, or for the user helper any personal account) and
// the server process runs in the expected session (the active console session) from an
// executable inside the installation directory (checkPipeServer; none of it needs a handle to the server process,
// which the gateway service cannot open). This defeats pipe-name squatting by another local account: it gets no input
// and shows no picture. It can still take the name of the user helper's pipe first; the helper then waits until the
// name is free. The secure helper's name cannot be taken (PipeName).
//
// Handles are opened for overlapped I/O and wrapped in an os.File, which puts them on the runtime poller, so read and
// write deadlines work as on the Unix socket.

// ErrPipePeer means the process at the other end of a pipe is not the expected one.
var ErrPipePeer = errors.New("ipc: pipe peer is not the expected process")

// ErrPipeTaken means a pipe cannot be created because its name exists already.
var ErrPipeTaken = errors.New("another process may own the name")

const (
	pipeBufferSize = 64 << 10
	// pipeMaxInstances is one connection plus the instance kept waiting for the next client
	pipeMaxInstances = 2
	// pipeBusyRetry is how long Accept waits before creating the next instance while all instances are in use (the
	// next one can be created only after a connection is closed)
	pipeBusyRetry = 250 * time.Millisecond
)

// PipeListener is the server side of a helper pipe.
type PipeListener struct {
	name  string
	allow *windows.SID
	sa    *windows.SecurityAttributes

	// check, if set, decides about a connected client instead of the token user test against allow
	check func(h windows.Handle) error

	mu      sync.Mutex
	closed  bool
	closeEv windows.Handle // set by Close; wakes a pending ConnectNamedPipe
	active  int            // connections handed out by Accept and not closed yet
	pending windows.Handle // the instance waiting for a client (created eagerly to claim the name)
	ov      *windows.Overlapped
}

// ListenPipe creates the pipe name (see PipeName) and claims it at once. allowClient is the only account (besides
// nobody else) whose processes Accept lets through; the DACL also admits SYSTEM to open it, but Accept rejects any
// client whose token user is not allowClient.
func ListenPipe(name string, allowClient *windows.SID) (*PipeListener, error) {
	if _, _, err := ParsePipeName(name); err != nil {
		return nil, err
	}
	if allowClient == nil || !allowClient.IsValid() {
		return nil, errors.New("ipc: no valid client SID for the pipe")
	}
	sddl, err := PipeSDDL(allowClient.String())
	if err != nil {
		return nil, err
	}
	// The owner is set to this process's user explicitly (not left to the token's default owner, which is
	// Administrators for SYSTEM and elevated tokens): the gateway checks the owner (checkPipeServer), and no other
	// non-administrator account can create an object owned by this user
	self, err := currentUserSID()
	if err != nil {
		return nil, err
	}
	// Creating further instances needs access too (being the owner is not enough); without it the name would be free
	// for a moment after each connection. Accept still refuses this account as a client
	return claimPipe(name, "O:"+self.String()+sddl+"(A;;GA;;;"+self.String()+")", allowClient)
}

// claimPipe is newPipeListener without a listener on failure.
func claimPipe(name, sddl string, allowClient *windows.SID) (*PipeListener, error) {
	l, err := newPipeListener(name, sddl, allowClient)
	if err != nil {
		if l != nil {
			windows.CloseHandle(l.closeEv) // nobody has seen l, and the caller may try again every second
		}
		return nil, err
	}
	return l, nil
}

// newPipeListener creates the pipe name with the security descriptor sddl and claims it at once; Accept lets through
// only clients whose token user is allowClient. If only creating the pipe fails, the listener is returned with the
// error: its Accept tries again to create the pipe.
func newPipeListener(name, sddl string, allowClient *windows.SID) (*PipeListener, error) {
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return nil, fmt.Errorf("ipc: pipe security descriptor: %w", err)
	}
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return nil, err
	}
	l := &PipeListener{
		name:    name,
		allow:   allowClient,
		sa:      &windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: sd},
		closeEv: ev,
		ov:      new(windows.Overlapped),
	}
	h, err := l.create(true)
	if err != nil {
		return l, err
	}
	l.pending = h
	return l, nil
}

// create makes an instance of the pipe. first (FILE_FLAG_FIRST_PIPE_INSTANCE) makes it fail if the name exists at all,
// which is used whenever this listener holds no instance.
func (l *PipeListener) create(first bool) (windows.Handle, error) {
	name, err := windows.UTF16PtrFromString(l.name)
	if err != nil {
		return windows.InvalidHandle, err
	}
	mode := uint32(windows.PIPE_ACCESS_DUPLEX | windows.FILE_FLAG_OVERLAPPED)
	if first {
		mode |= windows.FILE_FLAG_FIRST_PIPE_INSTANCE
	}
	h, err := windows.CreateNamedPipe(name, mode,
		windows.PIPE_TYPE_BYTE|windows.PIPE_READMODE_BYTE|windows.PIPE_WAIT|windows.PIPE_REJECT_REMOTE_CLIENTS,
		pipeMaxInstances, pipeBufferSize, pipeBufferSize, 0, l.sa)
	if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_PIPE_BUSY) {
		return windows.InvalidHandle, fmt.Errorf("ipc: cannot create pipe %s (%w): %w", l.name, ErrPipeTaken, err)
	}
	if err != nil {
		return windows.InvalidHandle, fmt.Errorf("ipc: cannot create pipe %s: %w", l.name, err)
	}
	return h, nil
}

// Addr returns the pipe name.
func (l *PipeListener) Addr() net.Addr { return pipeAddr(l.name) }

// Accept waits for a client and checks it. A client that is not the allowed account is disconnected and an error
// wrapping ErrPipePeer is returned (the caller logs it and calls Accept again). After Close it returns net.ErrClosed.
func (l *PipeListener) Accept() (net.Conn, error) {
	h, err := l.instance()
	if err != nil {
		return nil, err
	}
	for {
		err := l.connect(h)
		if err == nil {
			break
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			// A client opened this instance and closed it again before ConnectNamedPipe (for example a peer that
			// rejected this server at once): make the same instance listen again instead of failing Accept, which
			// would leave no instance under the name and stop the caller's accept loop
			windows.DisconnectNamedPipe(h)
			continue
		}
		windows.CloseHandle(h)
		return nil, err
	}
	// Claim the name again before anything else: h is now a connection, and it may be closed at any time
	l.refill(true)
	if l.check != nil {
		if err := l.check(h); err != nil {
			windows.DisconnectNamedPipe(h)
			windows.CloseHandle(h)
			return nil, err
		}
	} else if err := checkClientUser(h, l.allow); err != nil {
		windows.DisconnectNamedPipe(h)
		windows.CloseHandle(h)
		return nil, err
	}
	f := os.NewFile(uintptr(h), l.name)
	if f == nil {
		windows.CloseHandle(h)
		return nil, errors.New("ipc: invalid pipe handle")
	}
	l.mu.Lock()
	l.active++
	l.mu.Unlock()
	return &pipeConn{f: f, addr: pipeAddr(l.name), onClose: func() {
		l.mu.Lock()
		l.active--
		l.mu.Unlock()
		l.refill(false)
	}}, nil
}

// refill creates the instance waiting for the next client if there is none (all instances were in use when the last
// client connected). holding tells that the caller has a connected instance not yet counted in active. It does nothing
// after Close.
func (l *PipeListener) refill(holding bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed || (l.pending != 0 && l.pending != windows.InvalidHandle) {
		return
	}
	if h, err := l.create(!holding && l.active == 0); err == nil {
		l.pending = h
	}
}

// instance returns the pending instance, or creates a new one. While all instances are in use it waits quietly; when
// this listener holds no instance, a failure means someone else owns the name.
func (l *PipeListener) instance() (windows.Handle, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return windows.InvalidHandle, net.ErrClosed
		}
		if h := l.pending; h != 0 && h != windows.InvalidHandle {
			l.pending = 0
			l.mu.Unlock()
			return h, nil
		}
		active := l.active
		l.mu.Unlock()
		h, err := l.create(active == 0)
		if err == nil {
			return h, nil
		}
		if active == 0 {
			return windows.InvalidHandle, err
		}
		if ev, _ := windows.WaitForSingleObject(l.closeEv, uint32(pipeBusyRetry/time.Millisecond)); ev == windows.WAIT_OBJECT_0 {
			return windows.InvalidHandle, net.ErrClosed
		}
	}
}

// connect waits for a client on h (overlapped ConnectNamedPipe), or until Close.
func (l *PipeListener) connect(h windows.Handle) error {
	ev, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(ev)
	ov := l.ov // heap-allocated, kept alive by the listener while the kernel uses it
	*ov = windows.Overlapped{HEvent: ev}
	err = windows.ConnectNamedPipe(h, ov)
	switch {
	case err == nil, errors.Is(err, windows.ERROR_PIPE_CONNECTED):
		return nil
	case !errors.Is(err, windows.ERROR_IO_PENDING):
		return fmt.Errorf("ipc: ConnectNamedPipe: %w", err)
	}
	which, err := windows.WaitForMultipleObjects([]windows.Handle{ev, l.closeEv}, false, windows.INFINITE)
	if err != nil || which != windows.WAIT_OBJECT_0 {
		_ = windows.CancelIoEx(h, ov)
		var n uint32
		_ = windows.GetOverlappedResult(h, ov, &n, true)
		return net.ErrClosed
	}
	var n uint32
	if err := windows.GetOverlappedResult(h, ov, &n, false); err != nil && !errors.Is(err, windows.ERROR_PIPE_CONNECTED) {
		return fmt.Errorf("ipc: ConnectNamedPipe: %w", err)
	}
	return nil
}

// Close stops Accept and removes the pending instance. Connections already accepted stay open.
func (l *PipeListener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	_ = windows.SetEvent(l.closeEv)
	if l.pending != 0 && l.pending != windows.InvalidHandle {
		windows.CloseHandle(l.pending)
		l.pending = 0
	}
	// closeEv stays open: a concurrent Accept may still be waiting on it (it is released with the process)
	return nil
}

// PipeServerCheck is what the gateway expects of the process that serves a helper pipe.
// The owner is either one account (User; SYSTEM for -secure) or, with AnyPerson, any account of a person
// (isPersonalAccountSID; the user helper): the gateway service cannot ask which user is signed in to a session
// (WTSQuerySessionInformation is denied to it), so for -user it relies on the session and the installation directory.
type PipeServerCheck struct {
	User       *windows.SID // owner of the pipe object (the account the helper runs as), or nil with AnyPerson
	AnyPerson  bool         // accept any personal account as the owner (only if User is nil)
	Session    uint32       // Windows session id of the process
	InstallDir string       // the executable must be inside this directory (PathInsideDir)
}

// DialPipe connects to a helper pipe and checks the server process. timeout bounds the wait for a free instance.
func DialPipe(name string, want PipeServerCheck, timeout time.Duration) (net.Conn, error) {
	if _, _, err := ParsePipeName(name); err != nil {
		return nil, err
	}
	if (want.User == nil) != want.AnyPerson || (want.User != nil && !want.User.IsValid()) || want.InstallDir == "" {
		return nil, errors.New("ipc: incomplete pipe server check")
	}
	return dialPipeChecked(name, timeout, timeout, func(h windows.Handle) error { return checkPipeServer(h, want) })
}

// dialPipeChecked opens the client end of pipe name (waiting up to timeout for a free instance, and up to
// notFoundWait for the pipe to exist), runs check on the handle and wraps it in a net.Conn. On a failed check the
// handle is closed.
func dialPipeChecked(name string, timeout, notFoundWait time.Duration, check func(windows.Handle) error) (net.Conn, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	start := time.Now()
	deadline := start.Add(timeout)
	var h windows.Handle
	for {
		// SECURITY_IDENTIFICATION: the server may learn who we are but cannot act as us
		h, err = windows.CreateFile(p, pipeClientAccess, 0, nil, windows.OPEN_EXISTING,
			windows.FILE_FLAG_OVERLAPPED|windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil {
			break
		}
		// Busy: the single instance is in use. Not found: the helper is between instances or not started yet
		retry := errors.Is(err, windows.ERROR_PIPE_BUSY) ||
			(errors.Is(err, windows.ERROR_FILE_NOT_FOUND) && time.Since(start) < notFoundWait)
		if !retry || time.Now().After(deadline) {
			return nil, fmt.Errorf("ipc: cannot open pipe %s: %w", name, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err := check(h); err != nil {
		windows.CloseHandle(h)
		return nil, err
	}
	f := os.NewFile(uintptr(h), name)
	if f == nil {
		windows.CloseHandle(h)
		return nil, errors.New("ipc: invalid pipe handle")
	}
	return &pipeConn{f: f, addr: pipeAddr(name)}, nil
}

// pipeServerPID checks that h is the client end of a pipe and returns the process id of its server.
func pipeServerPID(h windows.Handle) (uint32, error) {
	var flags uint32
	if err := windows.GetNamedPipeInfo(h, &flags, nil, nil, nil); err != nil {
		return 0, fmt.Errorf("%w: not a pipe: %v", ErrPipePeer, err)
	}
	if flags&windows.PIPE_SERVER_END != 0 {
		return 0, fmt.Errorf("%w: opened the server end", ErrPipePeer)
	}
	var pid uint32
	if err := windows.GetNamedPipeServerProcessId(h, &pid); err != nil {
		return 0, fmt.Errorf("%w: cannot get the server process: %v", ErrPipePeer, err)
	}
	return pid, nil
}

// checkPipeServer checks the pipe instance h and the process that created it, without opening that process: the
// gateway service's account has no access to the processes of the signed-in user (their DACL admits the user and
// SYSTEM only), and it runs without SeDebugPrivilege.
//   - the account: the owner of the pipe object (ListenPipe sets it to the helper's user; a pipe created first by
//     another account has that account as its owner, and only administrators can give an object another owner)
//   - the session: GetNamedPipeServerSessionId
//   - the executable: the image name of the server process id (SystemProcessIdInformation, readable without a handle)
func checkPipeServer(h windows.Handle, want PipeServerCheck) error {
	pid, err := pipeServerPID(h)
	if err != nil {
		return err
	}
	owner, err := pipeOwner(h)
	if err != nil {
		return err
	}
	switch {
	case want.User != nil:
		if !owner.Equals(want.User) {
			return fmt.Errorf("%w: the pipe is owned by %s, expected %s", ErrPipePeer, owner.String(), want.User.String())
		}
	case want.AnyPerson:
		if !isPersonalAccountSID(owner.String()) {
			return fmt.Errorf("%w: the pipe is owned by %s, not by a personal account", ErrPipePeer, owner.String())
		}
	default:
		return errors.New("ipc: incomplete pipe server check")
	}
	var sess uint32
	if err := getNamedPipeServerSessionID(h, &sess); err != nil {
		return fmt.Errorf("%w: cannot get the server session: %v", ErrPipePeer, err)
	}
	if sess != want.Session {
		return fmt.Errorf("%w: server runs in session %d, expected %d", ErrPipePeer, sess, want.Session)
	}
	img, err := processImageOnDrive(pid, want.InstallDir)
	if err != nil {
		return fmt.Errorf("%w: cannot get the server executable: %v", ErrPipePeer, err)
	}
	if !PathInsideDir(img, want.InstallDir) {
		return fmt.Errorf("%w: server executable %s: %w", ErrPipePeer, img, ErrPathOutside)
	}
	return nil
}

// pipeOwner returns the owner of the pipe object behind h (opened with pipeClientAccess, which includes READ_CONTROL).
func pipeOwner(h windows.Handle) (*windows.SID, error) {
	sd, err := windows.GetSecurityInfo(h, windows.SE_KERNEL_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, fmt.Errorf("%w: cannot read the owner of the pipe: %v", ErrPipePeer, err)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return nil, fmt.Errorf("%w: the pipe has no owner", ErrPipePeer)
	}
	return owner, nil
}

var procGetNamedPipeServerSessionId = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetNamedPipeServerSessionId")

// getNamedPipeServerSessionID returns the Windows session of the process that created the pipe instance h.
func getNamedPipeServerSessionID(h windows.Handle, sess *uint32) error {
	if err := procGetNamedPipeServerSessionId.Find(); err != nil {
		return err
	}
	r, _, e := procGetNamedPipeServerSessionId.Call(uintptr(h), uintptr(unsafe.Pointer(sess)))
	if r == 0 {
		if e == nil || errors.Is(e, windows.ERROR_SUCCESS) {
			e = errors.New("GetNamedPipeServerSessionId failed")
		}
		return e
	}
	return nil
}

// systemProcessIDInformation is SYSTEM_PROCESS_ID_INFORMATION.
type systemProcessIDInformation struct {
	ProcessID uintptr
	ImageName windows.NTUnicodeString
}

// processImageNT returns the NT path of the executable of process pid (\Device\HarddiskVolumeN\...), without opening
// the process.
func processImageNT(pid uint32) (string, error) {
	size := uint16(512)
	for {
		buf := make([]uint16, size/2)
		info := systemProcessIDInformation{ProcessID: uintptr(pid)}
		info.ImageName.MaximumLength = size
		info.ImageName.Buffer = &buf[0]
		err := windows.NtQuerySystemInformation(windows.SystemProcessIdInformation, unsafe.Pointer(&info),
			uint32(unsafe.Sizeof(info)), nil)
		if errors.Is(err, windows.STATUS_INFO_LENGTH_MISMATCH) && info.ImageName.MaximumLength > size {
			size = info.ImageName.MaximumLength // the length needed
			continue
		}
		if err != nil {
			return "", err
		}
		return windows.UTF16ToString(buf[:info.ImageName.Length/2]), nil
	}
}

// processImageOnDrive returns the path of the executable of process pid on the drive of dir (C:\...), or an error if
// it is on another volume.
func processImageOnDrive(pid uint32, dir string) (string, error) {
	img, err := processImageNT(pid)
	if err != nil {
		return "", err
	}
	if len(dir) < 2 {
		return "", fmt.Errorf("invalid directory %q", dir)
	}
	drive := dir[:2]
	d, err := windows.UTF16PtrFromString(drive)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, windows.MAX_PATH)
	if _, err := windows.QueryDosDevice(d, &buf[0], uint32(len(buf))); err != nil {
		return "", fmt.Errorf("cannot get the device of %s: %w", drive, err)
	}
	device := windows.UTF16ToString(buf) // the first of the NUL-separated targets
	p, ok := NTPathToDrive(img, device, drive)
	if !ok {
		return "", fmt.Errorf("the executable %s is not on %s (%s)", img, drive, device)
	}
	return p, nil
}

// checkClientUser checks that the client connected to the server end h runs as want. The client's token is read by
// impersonating it (pipeClientToken; clients connect at the identification level, so the server can read the token
// but not act as the client), not by opening the client process: a process may not open the process of another
// account or of a higher integrity level (the user helper, at medium integrity, cannot open the gateway service's
// process or an elevated gateway), while impersonating a pipe client works across both.
func checkClientUser(h windows.Handle, want *windows.SID) error {
	tok, err := pipeClientToken(h)
	if err != nil {
		return fmt.Errorf("%w: cannot identify the client: %v", ErrPipePeer, err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("%w: cannot read the client's user: %v", ErrPipePeer, err)
	}
	if !tu.User.Sid.Equals(want) {
		return fmt.Errorf("%w: the client runs as %s, expected %s", ErrPipePeer, tu.User.Sid.String(), want.String())
	}
	return nil
}

// checkProcessUser checks that the token user of process pid is want.
func checkProcessUser(pid uint32, want *windows.SID) error {
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return fmt.Errorf("%w: cannot open process %d: %v", ErrPipePeer, pid, err)
	}
	defer windows.CloseHandle(ph)
	var tok windows.Token
	if err := windows.OpenProcessToken(ph, windows.TOKEN_QUERY, &tok); err != nil {
		return fmt.Errorf("%w: cannot open the token of process %d: %v", ErrPipePeer, pid, err)
	}
	defer tok.Close()
	tu, err := tok.GetTokenUser()
	if err != nil {
		return fmt.Errorf("%w: cannot read the token user of process %d: %v", ErrPipePeer, pid, err)
	}
	if !tu.User.Sid.Equals(want) {
		return fmt.Errorf("%w: process %d runs as %s, expected %s", ErrPipePeer, pid, tu.User.Sid.String(), want.String())
	}
	return nil
}

type pipeAddr string

func (pipeAddr) Network() string  { return "pipe" }
func (a pipeAddr) String() string { return string(a) }

// pipeConn is a net.Conn over a pipe handle. Errors after Close are reported as net.ErrClosed (see IsClosed).
type pipeConn struct {
	f       *os.File
	addr    pipeAddr
	once    sync.Once
	onClose func()
}

func (c *pipeConn) Read(b []byte) (int, error) {
	n, err := c.f.Read(b)
	return n, closedErr(err)
}

func (c *pipeConn) Write(b []byte) (int, error) {
	n, err := c.f.Write(b)
	return n, closedErr(err)
}

func (c *pipeConn) Close() error {
	err := os.ErrClosed
	c.once.Do(func() {
		err = c.f.Close()
		if c.onClose != nil {
			c.onClose()
		}
	})
	return closedErr(err)
}

func (c *pipeConn) LocalAddr() net.Addr                { return c.addr }
func (c *pipeConn) RemoteAddr() net.Addr               { return c.addr }
func (c *pipeConn) SetDeadline(t time.Time) error      { return c.f.SetDeadline(t) }
func (c *pipeConn) SetReadDeadline(t time.Time) error  { return c.f.SetReadDeadline(t) }
func (c *pipeConn) SetWriteDeadline(t time.Time) error { return c.f.SetWriteDeadline(t) }

func closedErr(err error) error {
	if errors.Is(err, os.ErrClosed) {
		return fmt.Errorf("%w (%v)", net.ErrClosed, err)
	}
	return err
}
