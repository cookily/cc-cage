package workbench

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"al.essio.dev/pkg/shellescape"
	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/diagnostics"
	"github.com/Lee-xeo/Claude-Cage/internal/managedproxy"
)

//go:embed account-network.sh
var setupAccountNetwork string

//go:embed account-relay.py
var accountRelay string

type accountNetworkLink struct {
	pid    int
	node   string
	done   chan struct{}
	cancel context.CancelFunc
}
type accountNetworks struct {
	mu    sync.Mutex
	links map[string]*accountNetworkLink
}

var (
	errUnsupportedAccountNetwork = errors.New("当前环境不支持这个账号出口")
	errAccountRouteFailed        = errors.New("账号专属网络启动失败，已阻止回落到环境出口")
)

type accountRouteError struct {
	message string
	cause   error
}

func (e *accountRouteError) Error() string { return e.message }
func (e *accountRouteError) Unwrap() error { return e.cause }
func (e *accountRouteError) Is(target error) bool {
	return target == errAccountRouteFailed
}

type limitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if rem := b.max - b.buf.Len(); rem > 0 {
		if len(p) > rem {
			b.buf.Write(p[:rem])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// accountNetworkBridge bridges an authenticated loopback TCP listener to a
// local Unix domain socket on Windows, where Win32-OpenSSH cannot dial local
// AF_UNIX sockets in -R reverse forwards. Every connection must present the
// per-link bearer token in Proxy-Authorization before any bytes reach target.
type accountNetworkBridge struct {
	ln    net.Listener
	token string
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func startAccountNetworkBridge(target string) (*accountNetworkBridge, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	b := &accountNetworkBridge{
		ln:    ln,
		token: randomToken(),
		conns: map[net.Conn]struct{}{},
	}
	go b.serve(target)
	return b, nil
}

func (b *accountNetworkBridge) addr() string { return b.ln.Addr().String() }

func (b *accountNetworkBridge) close() {
	_ = b.ln.Close()
	b.mu.Lock()
	for c := range b.conns {
		_ = c.Close()
	}
	b.mu.Unlock()
}

func (b *accountNetworkBridge) track(c net.Conn) {
	b.mu.Lock()
	b.conns[c] = struct{}{}
	b.mu.Unlock()
}

func (b *accountNetworkBridge) untrack(c net.Conn) {
	b.mu.Lock()
	delete(b.conns, c)
	b.mu.Unlock()
}

func (b *accountNetworkBridge) serve(target string) {
	for {
		client, err := b.ln.Accept()
		if err != nil {
			return
		}
		b.track(client)
		go func(c net.Conn) {
			defer func() {
				b.untrack(c)
				_ = c.Close()
			}()
			b.handle(c, target)
		}(client)
	}
}

func (b *accountNetworkBridge) handle(client net.Conn, target string) {
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReaderSize(client, 8192)
	var cleaned bytes.Buffer
	total := 0
	authorized := false
	wantHeader := "Bearer " + b.token
	for i := 0; ; i++ {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return
		}
		total += len(line)
		if total > 4096 {
			return
		}
		trimmed := strings.TrimRight(string(line), "\r\n")
		if trimmed == "" {
			cleaned.Write(line)
			break
		}
		if i > 0 {
			if colon := strings.IndexByte(trimmed, ':'); colon > 0 && strings.EqualFold(strings.TrimSpace(trimmed[:colon]), "Proxy-Authorization") {
				got := strings.TrimSpace(trimmed[colon+1:])
				if subtle.ConstantTimeCompare([]byte(got), []byte(wantHeader)) == 1 {
					authorized = true
				}
				continue
			}
		}
		cleaned.Write(line)
	}
	if !authorized {
		_, _ = client.Write([]byte("HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n"))
		return
	}
	_ = client.SetReadDeadline(time.Time{})
	upstream, err := net.DialTimeout("unix", target, 5*time.Second)
	if err != nil {
		_, _ = client.Write([]byte("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n"))
		return
	}
	b.track(upstream)
	defer func() {
		b.untrack(upstream)
		_ = upstream.Close()
	}()
	if _, err := upstream.Write(cleaned.Bytes()); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(upstream, reader)
		if cw, ok := upstream.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, upstream)
	if cw, ok := client.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	<-done
}

// Guest profile IDs can outlive registry IDs after recovery. The default
// profile can represent different subscriptions, so match its known subject.
func (s *Server) boundGuestAccount(id, subject string) (*claudeAccount, error) {
	// Recovery can already hold the account mutex. The registry is replaced atomically.
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return nil, err
	}
	if id != "" && id == list.PendingLogin && list.PendingProxyNode != "" {
		if !s.accountDesktopsSupported() {
			return nil, errUnsupportedAccountNetwork
		}
		return &claudeAccount{ID: id, ProxyNodeID: list.PendingProxyNode, ProxyViaID: list.PendingProxyVia}, nil
	}
	for i := range list.Accounts {
		a := &list.Accounts[i]
		if a.guestID() == id && a.ProxyNodeID != "" && (id != "default" || subject == "" || claudeIdentityHash(a.Email, a.Organization) == subject) {
			if !s.accountDesktopsSupported() {
				return nil, errUnsupportedAccountNetwork
			}
			return a, nil
		}
	}
	return nil, nil
}

// ensureAccountNetwork connects the account's namespace to its route: the
// exit, through via when the account chose a 前置.
func (s *Server) ensureAccountNetwork(ctx context.Context, id, exit, via string) error {
	if !validClaudeID(id) || !validClaudeID(exit) || via != "" && !validClaudeID(via) || !s.accountDesktopsSupported() {
		return errUnsupportedAccountNetwork
	}
	if err := s.validateAccountNode(exit, via); err != nil {
		return err
	}
	node := managedproxy.AccountRouteID(exit, via)
	if err := s.accountRouteApplied(node); err != nil {
		return err
	}
	m := &s.accountNetworks
	m.mu.Lock()
	defer m.mu.Unlock()
	gate, err := cage.OpenGateClient(s.instanceDir())
	if err != nil {
		return err
	}
	target, err := gate.PrepareAccountNode(ctx, node)
	if err != nil {
		diagnostics.Log("warn", "account-network", fmt.Sprintf("prepare node failed err=%v", err))
		return &accountRouteError{
			message: "账号节点尚未就绪，请更新环境并应用代理配置",
			cause:   err,
		}
	}
	if old := m.links[id]; old != nil {
		select {
		case <-old.done:
		default:
			if old.node == node {
				return nil
			}
			old.cancel()
			select {
			case <-old.done:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	ns := "net-" + id
	remote := "/tmp/socket-" + randomToken()[:24]
	forwardTarget := target
	relayFlags := ""
	var bridge *accountNetworkBridge
	if runtime.GOOS == "windows" {
		bridge, err = startAccountNetworkBridge(target)
		if err != nil {
			diagnostics.Log("warn", "account-network", fmt.Sprintf("windows bridge listen failed err=%v", err))
			return &accountRouteError{
				message: "账号专属网络本地中继启动失败，已阻止回落到环境出口",
				cause:   err,
			}
		}
		forwardTarget = bridge.addr()
		relayFlags = " --stdin-auth"
	}
	relayArgs := remote + " /run/account-routes/" + id + "/browser.sock " + hostToolsSocket + " " + strconv.Itoa(hostToolsPort) + relayFlags
	cmdline := "set -eu; sudo /bin/bash -c " + shellescape.Quote(setupAccountNetwork) + " -- " + id +
		"; exec sudo ip netns exec " + ns + " setpriv --reuid=\"$(id -u)\" --regid=\"$(id -g)\" --init-groups python3 -I -c " + shellescape.Quote(accountRelay) + " " + relayArgs
	life, cancel := context.WithCancel(s.lifetimeContext())
	cmd := s.sshCommandWithForwarding(life, "-T", "-o", "ExitOnForwardFailure=yes", "-R", remote+":"+forwardTarget, s.sshTarget(), "--", "/bin/bash -c "+shellescape.Quote(cmdline))
	stderr := &limitedBuffer{max: 2048}
	cmd.Stderr = stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		if bridge != nil {
			bridge.close()
		}
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		cancel()
		if bridge != nil {
			bridge.close()
		}
		return err
	}
	startedAt := time.Now()
	if err = cmd.Start(); err != nil {
		cancel()
		in.Close()
		if bridge != nil {
			bridge.close()
		}
		diagnostics.Log("warn", "account-network", fmt.Sprintf("ssh start failed err=%v", err))
		return &accountRouteError{
			message: "账号专属网络启动失败，已阻止回落到环境出口",
			cause:   err,
		}
	}
	if bridge != nil {
		if _, writeErr := io.WriteString(in, bridge.token+"\n"); writeErr != nil {
			cancel()
			in.Close()
			bridge.close()
			_ = cmd.Wait()
			diagnostics.Log("warn", "account-network", fmt.Sprintf("relay auth write failed err=%v", writeErr))
			return &accountRouteError{
				message: "账号专属网络启动失败，已阻止回落到环境出口",
				cause:   writeErr,
			}
		}
	}
	link := &accountNetworkLink{node: node, done: make(chan struct{}), cancel: cancel}
	type readySignal struct {
		pid     int
		readErr error
	}
	ready := make(chan readySignal, 1)
	waitDone := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(out)
		line, readErr := reader.ReadString('\n')
		prefix, ok := strings.CutPrefix(strings.TrimSpace(line), "ready ")
		pid := 0
		if ok {
			pid, _ = strconv.Atoi(prefix)
		}
		ready <- readySignal{pid: pid, readErr: readErr}
		io.Copy(io.Discard, reader)
		waitErr := cmd.Wait()
		waitDone <- waitErr
		in.Close()
		cancel()
		if bridge != nil {
			bridge.close()
		}
		close(link.done)
		m.mu.Lock()
		if m.links[id] == link {
			delete(m.links, id)
		}
		m.mu.Unlock()
	}()
	timer := time.NewTimer(25 * time.Second)
	defer timer.Stop()
	var failStage string
	var cause error
	select {
	case sig := <-ready:
		if sig.pid > 0 {
			link.pid = sig.pid
			if m.links == nil {
				m.links = map[string]*accountNetworkLink{}
			}
			m.links[id] = link
			return nil
		}
		failStage = "handshake"
		cause = sig.readErr
	case <-ctx.Done():
		failStage = "canceled"
		cause = ctx.Err()
	case <-timer.C:
		failStage = "timeout"
		cause = context.DeadlineExceeded
	}
	cancel()
	in.Close()
	if bridge != nil {
		bridge.close()
	}
	var waitErr error
	select {
	case waitErr = <-waitDone:
	case <-time.After(1 * time.Second):
	}
	exitCode := -1
	var exitErr *exec.ExitError
	if errors.As(waitErr, &exitErr) {
		exitCode = exitErr.ExitCode()
	}
	if cause == nil {
		cause = waitErr
	}
	stderrSummary := sanitizeAccountNetworkStderr(stderr.String())
	diagnostics.Log("warn", "account-network", fmt.Sprintf(
		"stage=%s elapsed_ms=%d exit=%d err=%v stderr=%q",
		failStage, time.Since(startedAt).Milliseconds(), exitCode, cause, stderrSummary,
	))
	msg := "账号专属网络启动失败，已阻止回落到环境出口"
	switch failStage {
	case "timeout":
		msg += "（等待客机专属通道就绪超时）"
	case "canceled":
		msg += "（请求已取消）"
	default:
		if exitCode >= 0 {
			msg += fmt.Sprintf("（SSH 通道退出码 %d）", exitCode)
		}
	}
	return &accountRouteError{message: msg, cause: cause}
}

func sanitizeAccountNetworkStderr(raw string) string {
	lines := strings.FieldsFunc(raw, func(r rune) bool { return r == '\r' || r == '\n' })
	var kept []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Keep short diagnostic lines; avoid echoing full filesystem paths or tokens.
		if len(line) > 160 {
			line = line[:160] + "..."
		}
		kept = append(kept, line)
		if len(kept) >= 4 {
			break
		}
	}
	return strings.Join(kept, " | ")
}

func (s *Server) accountForRoute(id string) (claudeAccount, error) {
	if id == "" {
		return claudeAccount{}, nil
	}
	s.claudeAccounts.mu.Lock()
	defer s.claudeAccounts.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return claudeAccount{}, err
	}
	a := list.find(id)
	if a == nil {
		if list.PendingLogin != id {
			return claudeAccount{}, errors.New("账号记录已变化，请重新选择账号")
		}
		return claudeAccount{ID: id, ProxyNodeID: list.PendingProxyNode, ProxyViaID: list.PendingProxyVia}, nil
	}
	return *a, nil
}

// Namespace entry happens outside the interactive shell and the Claude runner,
// preserving PTYs, supervision and the official CLI's complete process tree.
func (s *Server) routeAccountCommand(ctx context.Context, id, command string) (string, error) {
	a, err := s.accountForRoute(id)
	if err != nil {
		return "", err
	}
	if a.Source != "" {
		command = "export LOGIN_OWNER=" + a.ID + "; " + command
	}
	if a.ProxyNodeID == "" {
		return command, nil
	}
	return s.routeSelected(ctx, a, command)
}

func (s *Server) routeSelected(ctx context.Context, a claudeAccount, command string) (string, error) {
	if err := s.ensureAccountNetwork(ctx, a.ID, a.ProxyNodeID, a.ProxyViaID); err != nil {
		return "", err
	}
	opener := "/usr/local/lib/account-routes/" + a.ID + "/open"
	regionExports, setup := "", ""
	if tz, _ := s.accountRegionOverrides(a.route()); tz != "" {
		regionExports = " TZ=" + shellescape.Quote(tz)
		setup = accountTimezoneEnvironment(tz)
	}
	return wrapAccountNamespace("ip netns exec net-"+a.ID+" unshare -m", setup, "export ACCOUNT_BROWSER="+opener+" BROWSER="+opener+regionExports+"; "+command), nil
}

// Every login shell resets TZ from the guest environment file. Inside the
// account's private mount namespace that file is replaced by a copy carrying
// the node timezone, so nested login shells and tmux windows keep it without
// another variable in the user's environment. A failure keeps the
// environment's timezone rather than blocking the command.
func accountTimezoneEnvironment(tz string) string {
	return `environment=/etc/workbench/environment
if [ -f "$environment" ] && account_environment=$(mktemp /run/account-environment.XXXXXX); then
  { grep -v '^TZ=' "$environment" || [ $? -eq 1 ]; } >"$account_environment" &&
    printf 'TZ=%s\n' ` + shellescape.Quote(tz) + ` >>"$account_environment" &&
    chown --reference="$environment" "$account_environment" &&
    chmod --reference="$environment" "$account_environment" &&
    mount --bind "$account_environment" "$environment" || true
  rm -f "$account_environment"
fi
unset environment account_environment`
}

const accountNamespaceMaskSockets = `set -eu
mount --make-rprivate /
for endpoint in /run/systemd/resolve/io.systemd.Resolve /run/nscd/socket /run/dbus/system_bus_socket; do
  if [ -S "$endpoint" ]; then mount --bind /dev/null "$endpoint"; fi
done`

const accountNamespaceRunPayload = `script=$ROUTE_COMMAND; unset ROUTE_COMMAND SUDO_COMMAND SUDO_UID SUDO_GID SUDO_USER; exec /bin/bash -c "$script"`

// No shell supplied by the caller runs before setpriv drops root privileges.
// Used for persistent root-owned account namespaces (`ip netns exec net-<id>`)
// which inherently require passwordless sudo / CAP_SYS_ADMIN in the guest.
// setup runs as root inside the new namespace before privileges are dropped.
func wrapAccountNamespace(namespace, setup, command string) string {
	if setup != "" {
		setup += "\n"
	}
	enter := accountNamespaceMaskSockets + "\n" + setup + `exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups /bin/bash -c '` + accountNamespaceRunPayload + `'`
	return "exec env ROUTE_COMMAND=" + shellescape.Quote(command) + " sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM " + namespace + " /bin/bash -c " + shellescape.Quote(enter)
}

// wrapOfflineAccountNamespace isolates local identity discovery in an empty
// network namespace and private mount namespace (masking host resolver/IPC
// sockets) without sending traffic. It prefers privileged `unshare -nm`
// (dropping back to the invoking UID via setpriv) when available, and falls
// back to unprivileged `unshare -Urnm` without setpriv in non-root guests
// where `unshare -nm` returns EPERM (#814). It never falls back to running
// unisolated.
func wrapOfflineAccountNamespace(command string) string {
	return "ROUTE_COMMAND=" + shellescape.Quote(command) + "; export ROUTE_COMMAND\n" + offlineNamespaceScript()
}

// offlineNamespaceScript runs $ROUTE_COMMAND as wrapOfflineAccountNamespace
// says. cli_channel.py has the same text (OFFLINE), for the session list.
func offlineNamespaceScript() string {
	enterPrivileged := accountNamespaceMaskSockets + "\n" + `exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups /bin/bash -c '` + accountNamespaceRunPayload + `'`
	enterDirect := accountNamespaceMaskSockets + "\n" + accountNamespaceRunPayload
	probePrivileged := `set -eu; mount --make-rprivate /; exec setpriv --reuid="$SUDO_UID" --regid="$SUDO_GID" --init-groups true`
	return "if [ \"$(id -u)\" -eq 0 ] && unshare -nm /bin/bash -c 'set -eu; mount --make-rprivate /' 2>/dev/null; then\n" +
		"  exec unshare -nm /bin/bash -c " + shellescape.Quote(enterDirect) + "\n" +
		"fi\n" +
		"if command -v sudo >/dev/null 2>&1 && sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM unshare -nm /bin/bash -c " + shellescape.Quote(probePrivileged) + " 2>/dev/null; then\n" +
		"  exec sudo -n --preserve-env=ROUTE_COMMAND,HOME,USER,LOGNAME,TERM unshare -nm /bin/bash -c " + shellescape.Quote(enterPrivileged) + "\n" +
		"fi\n" +
		"exec unshare -Urnm /bin/bash -c " + shellescape.Quote(enterDirect)
}

// setLoginDraftNode saves the exit of the account being added. Its route is
// in the core by then (checkLoginExit), or goes in at the core's next start.
func (s *Server) setLoginDraftNode(id, node string, asked *string) error {
	m := &s.claudeAccounts
	m.mu.Lock()
	defer m.mu.Unlock()
	list, err := s.loadClaudeAccounts()
	if err != nil {
		return err
	}
	if id == "" || list.PendingLogin != id {
		return errors.New("新增账号授权已结束，请刷新")
	}
	via, err := s.nextAccountVia(node, list.PendingProxyVia, asked)
	if err != nil {
		return err
	}
	if node == list.PendingProxyNode && via == list.PendingProxyVia {
		return nil
	}
	if s.claudeLoginActive(id) {
		return errors.New("已有授权正在进行，请先完成或取消")
	}
	list.PendingProxyNode, list.PendingProxyVia = node, via
	return s.saveClaudeAccounts(list)
}

// checkLoginExit checks the exit of an account to be added, before anything
// is saved. errAccountRouteConfirm: its route needs a restart of the core.
func (s *Server) checkLoginExit(node string, asked *string) error {
	m := &s.claudeAccounts
	m.mu.Lock()
	list, err := s.loadClaudeAccounts()
	m.mu.Unlock()
	if err != nil {
		return err
	}
	via, err := s.nextAccountVia(node, list.PendingProxyVia, asked)
	if err != nil {
		return err
	}
	if s.accountRouteRestarts(node, via) {
		return errAccountRouteConfirm
	}
	return nil
}

// applyLoginExit saves the exit of an account to be added and applies its
// route, so the sign-in that follows can go out through it: the sign-in's
// request holds the operation lock, which the restart of the core needs. It
// returns the job to wait for, "" when there is nothing to apply.
func (s *Server) applyLoginExit(in claudeAccountInput) (string, error) {
	if in.ProxyNodeID == nil || *in.ProxyNodeID == "" || !s.accountDesktopsSupported() {
		return "", errors.New("仅可为新增的 Linux 账号选择代理节点")
	}
	if !s.op.TryLock() {
		return "", errTerminalBusy
	}
	defer s.op.Unlock()
	err := s.checkLoginExit(*in.ProxyNodeID, in.ProxyViaID)
	restart := errors.Is(err, errAccountRouteConfirm)
	if err != nil && !(restart && in.ConfirmApply) {
		return "", err
	}
	selection, err := s.selectClaudeAccount("", true, "")
	if err != nil {
		return "", err
	}
	if err := s.setLoginDraftNode(selection.ID, *in.ProxyNodeID, in.ProxyViaID); err != nil || !restart {
		return "", err
	}
	job := s.applyAccountRoutesNow(true)
	if job == "" {
		return "", managedproxy.ErrAccountViaNotApplied
	}
	return job, nil
}

// nextAccountVia is the 前置 an account gets with exit: the one asked for, or
// else the one it has, so changing the exit never turns it off by itself
// (user, 2026-12-01). There is none without an exit of its own, nor with a
// Ferry exit, which goes through the environment's. The route is checked.
func (s *Server) nextAccountVia(exit, current string, asked *string) (string, error) {
	if exit == "" {
		return "", nil
	}
	via := current
	if asked != nil {
		via = *asked
	} else if via != "" {
		store, err := managedproxy.Load(s.profile)
		if err != nil {
			return "", err
		}
		store.ViaRelaySources = s.ferryRelaySources(store)
		if store.RelayedNode(exit) {
			via = ""
		}
	}
	if via == exit {
		return "", managedproxy.ErrAccountViaIsExit
	}
	return via, s.validateAccountNode(exit, via)
}

// validateAccountNode checks an account exit, through via when set.
func (s *Server) validateAccountNode(exit, via string) error {
	store, err := managedproxy.Load(s.profile)
	if err != nil {
		return err
	}
	if !validClaudeID(exit) || via != "" && !validClaudeID(via) {
		return errors.New("代理节点无效，请重新选择")
	}
	store.ViaRelaySources = s.ferryRelaySources(store)
	return store.CheckAccountRoute(exit, via)
}

// accountRoutes are what the store needs to render every account's route:
// Ferry's source, whose exits go through the environment's 前置, and the
// exits accounts use through a 前置 they chose. applyProxy sets them.
func (s *Server) accountRoutes(p managedproxy.Store) ([]string, []managedproxy.AccountVia) {
	var vias []managedproxy.AccountVia
	add := func(exit, via string) {
		v := managedproxy.AccountVia{Exit: exit, Via: via}
		if exit != "" && via != "" && !slices.Contains(vias, v) {
			vias = append(vias, v)
		}
	}
	list, err := s.loadClaudeAccounts()
	if err != nil {
		// Not readable now: keep the pairs of the last apply rather than
		// dropping every chosen 前置 from the core.
		return s.ferryRelaySources(p), p.AccountVias
	}
	for _, a := range list.Accounts {
		add(a.ProxyNodeID, a.ProxyViaID)
	}
	add(list.PendingProxyNode, list.PendingProxyVia)
	return s.ferryRelaySources(p), vias
}

// ferryRelaySources is Ferry's source, when the store has it. With its state
// unreadable now, it is the one of the last apply: without it, Ferry's exits
// would be dialed directly.
func (s *Server) ferryRelaySources(p managedproxy.Store) []string {
	state, err := readFerryState(s.profile)
	if err != nil {
		return p.ViaRelaySources
	}
	if index := ferrySourceIndex(p, state); index >= 0 {
		return []string{p.Sources[index].ID}
	}
	return nil
}

// errAccountRouteConfirm: the running core lacks the route, and putting it in
// restarts the core, which cuts every connection. Nothing was changed. The
// page asks the user first, then sends the request again with confirm_apply
// (user, 2026-12-01); accountRouteConfirm is its X-Cage-Recovery.
var errAccountRouteConfirm = errors.New("应用账号线路失败，原因是还没有确认（代理核心会重启，所有连接会断开）。解决建议：重新操作，并在提示中确认。")

const accountRouteConfirm = "account-route-confirm"

// missingAccountRoute says the store applied to the core does not render this
// account route as the store would now: a chosen 前置 registered, a Ferry exit
// going through the environment's 前置. Other accounts' routes do not matter.
func missingAccountRoute(p managedproxy.Store, ferry []string, route, exit string) bool {
	want := p
	want.ViaRelaySources = ferry
	return !p.HasAccountRoute(route) || p.RelayedNode(exit) != want.RelayedNode(exit)
}

// appliedProxyStore is the store the core runs from. Without one, the next
// apply renders every account route, and the gate reports it meanwhile.
func (s *Server) appliedProxyStore() (managedproxy.Store, bool) {
	cfg, err := loadConfig(s.configPath)
	if err != nil {
		return managedproxy.Store{}, false
	}
	p, err := managedproxy.Applied(s.profile, cfg.ProxyURL, cfg.ProxyRevision)
	return p, err == nil
}

// accountCoreRunning: a core that does not run cuts nothing off, and its next
// start (applyProxy) renders the routes.
func (s *Server) accountCoreRunning(p managedproxy.Store) bool {
	ctx, cancel := context.WithTimeout(s.lifetimeContext(), 3*time.Second)
	defer cancel()
	return proxyCoreRunning(ctx, s.profile, p)
}

// accountRouteRestarts says an account's route needs a restart of the core.
func (s *Server) accountRouteRestarts(exit, via string) bool {
	if exit == "" {
		return false
	}
	p, ok := s.appliedProxyStore()
	return ok && missingAccountRoute(p, s.ferryRelaySources(p), managedproxy.AccountRouteID(exit, via), exit) && s.accountCoreRunning(p)
}

// pendingAccountRoutes are the routes of these accounts that the running core
// lacks, for the page.
func (s *Server) pendingAccountRoutes(accounts []claudeAccount) map[string]bool {
	pending := map[string]bool{}
	if !slices.ContainsFunc(accounts, func(a claudeAccount) bool { return a.ProxyNodeID != "" }) {
		return pending
	}
	p, ok := s.appliedProxyStore()
	if !ok {
		return pending
	}
	ferry := s.ferryRelaySources(p)
	for _, a := range accounts {
		if a.ProxyNodeID != "" && p.CheckAccountRoute(a.ProxyNodeID, a.ProxyViaID) == nil && missingAccountRoute(p, ferry, a.route(), a.ProxyNodeID) {
			pending[a.route()] = true
		}
	}
	if len(pending) > 0 && !s.accountCoreRunning(p) {
		return map[string]bool{}
	}
	return pending
}

// accountRouteApplied says the running core has this account route. Without
// it, the account does not go out another way: the route goes in when that
// cuts nothing off, and until then the account waits or the user applies it.
func (s *Server) accountRouteApplied(route string) error {
	if _, err := loadConfig(s.configPath); err != nil {
		return err
	}
	p, ok := s.appliedProxyStore()
	if !ok || !missingAccountRoute(p, s.ferryRelaySources(p), route, p.AccountExit(route)) {
		return nil
	}
	if s.canApplyQuietly() {
		s.applyAccountRoutesNow(false)
	} else {
		s.accountRoutesWaiting.Store(true)
	}
	return managedproxy.ErrAccountViaNotApplied
}

// accountRoutesStale says the running core lacks an account route the
// store would render now (accountRoutes).
func (s *Server) accountRoutesStale() bool {
	p, ok := s.appliedProxyStore()
	if !ok {
		return false // nothing applied: the next apply renders them
	}
	ferry, vias := s.accountRoutes(p)
	if !slices.Equal(p.ViaRelaySources, ferry) {
		return true
	}
	for _, v := range vias {
		if !slices.Contains(p.AccountVias, v) {
			return true
		}
	}
	return false
}

// applyAccountRoutesNow applies the store again (the core restarts, as for a
// change of the environment's route) when the running core lacks an account
// route; the caller saved the accounts first. confirmed: the user agreed to
// it; otherwise it only goes in while canApplyQuietly. It returns the job.
// While another job runs (an account's Desktop starting, say) it is queued and
// returns "": the network monitor starts it once that job ends
// (refreshProxySubscriptions), and checks again if nobody confirmed it.
func (s *Server) applyAccountRoutesNow(confirmed bool) string {
	if !s.accountRoutesStale() {
		return ""
	}
	job, err := s.submitJob("proxy", func() error { return s.applyAccountRoutes(confirmed) })
	if err != nil {
		if confirmed {
			s.accountRoutesPending.Store(true)
		} else {
			s.accountRoutesWaiting.Store(true)
		}
		return ""
	}
	return job.ID
}

// applyAccountRoutes is the job: a restart of the core with every account
// route, unless an apply since did it or the core no longer runs. One nobody
// confirmed goes on waiting if connections were made since it was queued.
func (s *Server) applyAccountRoutes(confirmed bool) error {
	if p, ok := s.appliedProxyStore(); !ok || !s.accountRoutesStale() || !s.accountCoreRunning(p) {
		return nil
	}
	if !confirmed && !s.canApplyQuietly() {
		s.accountRoutesWaiting.Store(true)
		return nil
	}
	return proxyActionFailure("restart", s.changeProxy("restart", proxyInput{}, nil))
}

// setAccountNode changes an account's exit and 前置 in list, which the caller
// saves; restart says the core must then restart for the route, which the
// user confirmed. The caller holds the operation and account locks, also used
// by terminal admission.
func (s *Server) setAccountNode(list *claudeAccountList, in claudeAccountInput) (restart bool, err error) {
	a := list.find(in.ID)
	if a == nil || in.Action != "update" || !s.accountDesktopsSupported() {
		return false, errors.New("当前环境不支持账号出口")
	}
	node := *in.ProxyNodeID
	via, err := s.nextAccountVia(node, a.ProxyViaID, in.ProxyViaID)
	if err != nil {
		return false, err
	}
	// Asked for only once nothing else can refuse the change.
	confirm := func() (bool, error) {
		restart := s.accountRouteRestarts(node, via)
		if restart && !in.ConfirmApply {
			return false, errAccountRouteConfirm
		}
		return restart, nil
	}
	if node == a.ProxyNodeID && via == a.ProxyViaID && !a.DesktopDedicatedNetwork {
		return confirm()
	}
	for _, t := range s.terminals.snapshot() {
		if t["claude_account_id"] == a.ID && t["closed"] == false {
			return false, errors.New("请先关闭该账号的终端，再切换出口")
		}
	}
	if s.mobileCLI.activeAccounts()[a.ID] > 0 {
		return false, errors.New("请等待该账号的手机任务结束后再切换出口")
	}
	if s.vmRunning() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		id := a.DesktopInstanceID
		if id == "" {
			id = a.ID
		} // Directories created by earlier workbenches.
		unit := "desktop-" + id + ".service"
		if id == "default" {
			unit = "desktop-session.service"
		}
		state, err := s.guest(ctx, fmt.Sprintf("systemctl show --property=ActiveState --value %s", unit))
		if err != nil {
			return false, errors.New("无法确认账号 Desktop 状态，暂未更改出口")
		}
		switch strings.TrimSpace(string(state)) {
		case "inactive", "failed":
		default:
			return false, errors.New("请先关闭该账号的 Desktop，再切换出口")
		}
		if a.ProxyNodeID != "" {
			if err := s.checkAccountNetworkIdle(ctx, a.ID, "无法确认账号进程状态，暂未更改出口", "该账号仍有后台进程，请结束后再切换出口"); err != nil {
				return false, err
			}
		}
	}
	if restart, err = confirm(); err != nil {
		return false, err
	}
	a.ProxyNodeID, a.ProxyViaID = node, via
	a.DesktopDedicatedNetwork = false
	return restart, nil
}

func (s *Server) checkAccountNetworkIdle(ctx context.Context, id, probeErrMsg, busyErrMsg string) error {
	m := &s.accountNetworks
	m.mu.Lock()
	relayPID := 0
	if link := m.links[id]; link != nil {
		select {
		case <-link.done:
		default:
			relayPID = link.pid
		}
	}
	m.mu.Unlock()
	ns := "net-" + id
	pids, err := s.guest(ctx, "if test -e /run/netns/"+ns+"; then sudo ip netns pids "+ns+"; fi")
	if err != nil {
		return errors.New(probeErrMsg)
	}
	for _, pid := range strings.Fields(string(pids)) {
		if pid != strconv.Itoa(relayPID) {
			return errors.New(busyErrMsg)
		}
	}
	return nil
}

func (s *Server) stopAccountNetworkLink(id string) {
	m := &s.accountNetworks
	m.mu.Lock()
	link := m.links[id]
	if link != nil {
		delete(m.links, id)
	}
	m.mu.Unlock()
	if link != nil && link.cancel != nil {
		link.cancel()
	}
}
