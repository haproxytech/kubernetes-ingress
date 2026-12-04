// Package haproxytest contains protocol fixtures shared by reconciliation tests.
package haproxytest

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

const (
	Info        = "Name: HAProxy\nVersion: 3.4.7\nRelease_date: 2026/10/14\nNbthread: 1\n"
	StateHeader = "# be_id be_name srv_id srv_name srv_addr srv_op_state srv_admin_state " +
		"srv_uweight srv_iweight srv_time_since_last_change srv_check_status srv_check_result " +
		"srv_check_health srv_check_state srv_agent_state bk_f_forced_id srv_f_forced_id srv_fqdn " +
		"srv_port srvrecord srv_use_ssl srv_check_port srv_check_addr srv_agent_addr srv_agent_port"
)

// Socket keeps the production transport real and replaces only its remote peer.
// complete=false drops the completion trailer, as on an interrupted socket read.
func Socket(t *testing.T, reply func(string) (body string, complete bool)) string {
	t.Helper()
	root, err := os.MkdirTemp("", "ingress-runtime-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	socket := filepath.Join(root, "s")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var workers sync.WaitGroup
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer conn.Close()
				line, readErr := bufio.NewReader(conn).ReadString('\n')
				if readErr != nil {
					t.Errorf("read runtime request: %v", readErr)
					return
				}
				command := strings.TrimSpace(strings.TrimPrefix(line, "set severity-output number;"))
				if command == "show info" {
					_, _ = io.WriteString(conn, "\n"+Info+"\n")
					return
				}
				barrier := strings.HasSuffix(command, ";show info")
				command = strings.TrimSuffix(strings.TrimSuffix(command, ";show info"), ";")
				body, complete := reply(command)
				output := "\n" + strings.TrimSuffix(body, "\n") + "\n\n"
				if barrier && complete {
					output += Info + "\n"
				}
				_, _ = io.WriteString(conn, output)
			}()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done; workers.Wait() })
	return socket
}

type Server struct {
	Address string
	Port    int64
	Admin   uint64
}

type Runtime struct {
	mu       sync.Mutex
	servers  map[string]map[string]Server
	busy     map[string]bool
	commands []string
}

func NewRuntime(t *testing.T) (*Runtime, string) {
	t.Helper()
	r := &Runtime{servers: map[string]map[string]Server{}, busy: map[string]bool{}}
	return r, Socket(t, r.reply)
}

func (r *Runtime) ClearServers() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.servers = map[string]map[string]Server{}
}

func (r *Runtime) Backend(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.servers[name] == nil {
		r.servers[name] = map[string]Server{}
	}
}

func (r *Runtime) Add(backend, name, address string, port int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.servers[backend] == nil {
		r.servers[backend] = map[string]Server{}
	}
	r.servers[backend][name] = Server{Address: address, Port: port}
}

func (r *Runtime) Busy(backend, name string, busy bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.busy[backend+"/"+name] = busy
}

func (r *Runtime) Server(backend, name string) (Server, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.servers[backend][name]
	return s, ok
}

func (r *Runtime) Commands() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.commands...)
}

func (r *Runtime) reply(command string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var results []string
	for _, part := range strings.Split(command, ";") {
		r.commands = append(r.commands, part)
		results = append(results, r.execute(part))
	}
	return strings.Join(results, "\n\n"), true
}

func (r *Runtime) execute(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 4 && fields[0] == "show" && fields[1] == "servers" && fields[2] == "state" {
		backend := fields[3]
		servers, exists := r.servers[backend]
		if !exists {
			return "[3]: Can't find backend."
		}
		rows := []string{"1", StateHeader}
		names := make([]string, 0, len(servers))
		for name := range servers {
			names = append(names, name)
		}
		slices.Sort(names)
		for i, name := range names {
			s := servers[name]
			operational := 2
			if s.Admin&(1|2|32) != 0 {
				operational = 0
			}
			rows = append(rows, fmt.Sprintf("1 %s %d %s %s %d %d 1 1 0 1 0 0 0 0 0 0 - %d - 0 0 - - 0", backend, i+1, name, s.Address, operational, s.Admin, s.Port))
		}
		return strings.Join(rows, "\n")
	}
	if len(fields) < 3 {
		return "[3]: Invalid command."
	}
	backend, name, found := strings.Cut(fields[2], "/")
	if !found {
		return "[3]: Invalid server target."
	}
	servers, exists := r.servers[backend]
	if !exists {
		return "[3]: No such backend."
	}
	if fields[0] == "add" && fields[1] == "server" && len(fields) >= 4 {
		if _, exists := servers[name]; exists {
			return "[3]: Already exists."
		}
		host, port, err := net.SplitHostPort(fields[3])
		if err != nil {
			return "[3]: Invalid address."
		}
		p, err := strconv.ParseInt(port, 10, 64)
		if err != nil {
			return "[3]: Invalid port."
		}
		servers[name] = Server{Address: host, Port: p, Admin: 1}
		return ""
	}
	s, exists := servers[name]
	if !exists {
		return "[3]: No such server."
	}
	if fields[0] == "del" && fields[1] == "server" {
		if s.Admin&(1|2|32) == 0 {
			return "[3]: Only servers in maintenance mode can be deleted."
		}
		if r.busy[fields[2]] {
			return "[3]: Server still has connections attached to it, cannot remove it."
		}
		delete(servers, name)
		return ""
	}
	if fields[0] == "enable" {
		if fields[1] == "server" {
			s.Admin &^= 1
		}
		servers[name] = s
		return ""
	}
	if fields[0] == "set" && fields[1] == "server" && len(fields) >= 5 {
		switch fields[3] {
		case "state":
			switch fields[4] {
			case "maint":
				s.Admin |= 1
			case "ready":
				s.Admin &^= 1 | 2 | 8 | 16 | 32
			case "drain":
				s.Admin |= 8
			default:
				return "[3]: Invalid state."
			}
		case "addr":
			s.Address = fields[4]
			if len(fields) >= 7 && fields[5] == "port" {
				s.Port, _ = strconv.ParseInt(fields[6], 10, 64)
			}
		default:
			return "[3]: Invalid server setting."
		}
		servers[name] = s
		return ""
	}
	return "[3]: Unsupported command."
}
