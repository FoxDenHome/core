//go:build linux

package e2e

import (
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/FoxDenHome/core/foxingress/internal/testenv"
	"gopkg.in/yaml.v3"
)

// serviceManager is the part of systemd a handoff needs: a notification socket
// with a file descriptor store.
type serviceManager struct {
	t      *testing.T
	conn   *net.UnixConn
	binary string
	env    []string
	ready  chan struct{}

	lock  sync.Mutex
	store []int
}

func startServiceManager(t *testing.T, configFile string) *serviceManager {
	t.Helper()

	dir := t.TempDir()
	binary := filepath.Join(dir, "foxIngress")
	if out, err := exec.Command("go", "build", "-o", binary, "../cmd/foxIngress").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}

	socket := filepath.Join(dir, "notify")
	c, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		t.Fatalf("listen on notification socket: %v", err)
	}
	m := &serviceManager{
		t:      t,
		conn:   c,
		binary: binary,
		env:    append(os.Environ(), "NOTIFY_SOCKET="+socket, "CONFIG_FILE="+configFile),
		ready:  make(chan struct{}, 1),
	}
	t.Cleanup(func() {
		_ = c.Close()
		m.closeStore()
	})
	go m.serve()
	return m
}

func (m *serviceManager) closeStore() {
	m.lock.Lock()
	defer m.lock.Unlock()
	for _, fd := range m.store {
		_ = syscall.Close(fd)
	}
	m.store = nil
}

func (m *serviceManager) serve() {
	buf := make([]byte, 4096)
	oob := make([]byte, 4096)
	for {
		n, oobn, _, _, err := m.conn.ReadMsgUnix(buf, oob)
		if err != nil {
			return
		}
		var fds []int
		messages, _ := syscall.ParseSocketControlMessage(oob[:oobn])
		for _, message := range messages {
			rights, _ := syscall.ParseUnixRights(&message)
			fds = append(fds, rights...)
		}

		switch message := string(buf[:n]); {
		case message == "READY=1":
			m.ready <- struct{}{}
		case strings.HasPrefix(message, "FDSTORE=1\n"):
			m.lock.Lock()
			m.store = append(m.store, fds...)
			m.lock.Unlock()
			fds = nil
		case strings.HasPrefix(message, "FDSTOREREMOVE=1\n"):
			m.closeStore()
		}
		for _, fd := range fds {
			_ = syscall.Close(fd)
		}
	}
}

// start runs foxIngress with everything in the store, and returns once it is
// ready.
func (m *serviceManager) start() *exec.Cmd {
	m.t.Helper()

	// Only the shell knows the PID that it, and so foxIngress, has
	cmd := exec.Command("sh", "-c", `LISTEN_PID=$$ exec "$0"`, m.binary)
	m.lock.Lock()
	cmd.Env = append(m.env[:len(m.env):len(m.env)], "LISTEN_FDS="+strconv.Itoa(len(m.store)))
	for _, fd := range m.store {
		dup, err := syscall.Dup(fd)
		if err != nil {
			m.t.Fatalf("dup: %v", err)
		}
		// Or the child would have it twice
		syscall.CloseOnExec(dup)
		file := os.NewFile(uintptr(dup), "stored")
		defer func() {
			_ = file.Close()
		}()
		cmd.ExtraFiles = append(cmd.ExtraFiles, file)
	}
	m.lock.Unlock()
	cmd.Stderr = m.t.Output()

	if err := cmd.Start(); err != nil {
		m.t.Fatalf("start: %v", err)
	}
	m.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	select {
	case <-m.ready:
	case <-time.After(requestTimeout):
		m.t.Fatal("foxIngress did not become ready")
	}
	return cmd
}

func (m *serviceManager) stop(cmd *exec.Cmd) {
	m.t.Helper()

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		m.t.Fatalf("signal: %v", err)
	}
	if err := cmd.Wait(); err != nil {
		m.t.Fatalf("foxIngress exited: %v", err)
	}
}

func (m *serviceManager) stored() int {
	m.lock.Lock()
	defer m.lock.Unlock()
	return len(m.store)
}

func writeHandoffConfig(t *testing.T, path string, listen string, backend *testenv.BackendRef) {
	t.Helper()

	raw, err := yaml.Marshal(map[string]any{
		"listeners": map[string]any{"http": listen},
		"hosts": map[string]any{
			"ws.example.com": map[string]any{
				"http": map[string]any{"host": backend.Host, "port": backend.Port},
			},
		},
	})
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// TestHandoffBetweenProcesses restarts the real program.
func TestHandoffBetweenProcesses(t *testing.T) {
	host, port := reserveClosedPort(t)
	addr := net.JoinHostPort(host, itoa(port))
	configFile := filepath.Join(t.TempDir(), "config.yml")
	backend := startUpgradeBackend(t)
	writeHandoffConfig(t, configFile, addr, backend)

	m := startServiceManager(t, configFile)
	cmd := m.start()

	// More descriptors than fit in one message
	const count = 150
	streams := make([]*stream, count)
	for i := range streams {
		streams[i] = dialStream(t, addr)
		streams[i].send(upgradeRequest)
	}
	for _, c := range streams {
		c.expectUpgrade()
	}
	negotiating := dialStream(t, addr)
	negotiating.send(upgradeRequest[:20])
	time.Sleep(50 * time.Millisecond)

	m.stop(cmd)
	if got := m.stored(); got != 1 {
		t.Fatalf("%d descriptors stored, want 1", got)
	}

	// While nothing is running, clients can still connect and send
	early := dialStream(t, addr)
	early.send(upgradeRequest)
	for _, c := range streams {
		c.send("ping")
	}

	cmd = m.start()
	if got := m.stored(); got != 0 {
		t.Fatalf("%d descriptors left in the store", got)
	}
	for _, c := range streams {
		c.expect("ping")
	}
	early.expectUpgrade()
	negotiating.send(upgradeRequest[20:])
	negotiating.expectUpgrade()

	if err := early.CloseWrite(); err != nil {
		t.Fatalf("half-close: %v", err)
	}
	early.expect("bye")
	early.expectEOF()
	if err := streams[0].CloseWrite(); err != nil {
		t.Fatalf("half-close: %v", err)
	}
	streams[0].expect("bye")
	streams[0].expectEOF()

	// Another address: open connections carry on, and nothing holds on to the
	// old listener
	newHost, newPort := reserveClosedPort(t)
	newAddr := net.JoinHostPort(newHost, itoa(newPort))
	writeHandoffConfig(t, configFile, newAddr, backend)
	m.stop(cmd)
	cmd = m.start()
	streams[1].send("pong")
	streams[1].expect("pong")
	moved := dialStream(t, newAddr)
	moved.send(upgradeRequest)
	moved.expectUpgrade()
	if c, err := net.Dial("tcp", addr); err == nil {
		_ = c.Close()
		t.Error("the old address still accepts connections")
	}

	m.stop(cmd)
}
