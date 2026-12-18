package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/creack/pty"
	"golang.org/x/term"
)

func accountFromEnv() string {
	d := os.Getenv("CLAUDE_CONFIG_DIR")
	if d == "" {
		return "claude"
	}
	b := strings.TrimPrefix(filepath.Base(filepath.Clean(d)), ".")
	b = strings.TrimPrefix(b, "claude-")
	if b == "" {
		return "claude"
	}
	return b
}

func cmdRun(args []string) int {
	account := ""
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			args = args[1:]
			break
		}
		if a == "--account" && len(args) > 1 {
			account = args[1]
			args = args[2:]
			continue
		}
		if strings.HasPrefix(a, "--account=") {
			account = strings.TrimPrefix(a, "--account=")
			args = args[1:]
			continue
		}
		break
	}
	if len(args) == 0 {
		args = []string{"claude"}
	}
	if account == "" {
		account = accountFromEnv()
	}
	bin, err := exec.LookPath(args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "ccr: %s não encontrado no PATH\n", args[0])
		return 127
	}
	cmd := exec.Command(bin, args[1:]...)
	id := randHex(4)
	cmd.Env = append(os.Environ(), "CCR_SESSION="+id)

	stdin := int(os.Stdin.Fd())
	if !term.IsTerminal(stdin) || !term.IsTerminal(int(os.Stdout.Fd())) || os.Getenv("CCR_DISABLE") == "1" {
		// Sem terminal (pipe, -p, scripts): roda direto, sem espelhar.
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return exitCode(cmd.Run())
	}

	w := &wrapper{cmd: cmd, account: account, id: id, args: args}
	return w.run()
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if st, ok := ee.Sys().(syscall.WaitStatus); ok && st.Signaled() {
			return 128 + int(st.Signal())
		}
		return ee.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "ccr:", err)
	return 1
}

type wrapper struct {
	cmd     *exec.Cmd
	account string
	id      string
	args    []string
	ptmx    *os.File

	mu        sync.Mutex
	size      Size // tamanho atual do pty
	remote    bool // tamanho imposto pelo celular
	hub       *frameWriter
	hubConn   net.Conn
	out       chan []byte
	dropped   bool
	done      chan struct{}
	startedAt time.Time
	title     string
}

func localSize() Size {
	c, r, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || c <= 0 || r <= 0 {
		return Size{80, 24}
	}
	return Size{c, r}
}

func (w *wrapper) setPty(s Size) {
	_ = pty.Setsize(w.ptmx, &pty.Winsize{Cols: uint16(s.Cols), Rows: uint16(s.Rows)})
	w.size = s
}

func (w *wrapper) run() int {
	w.startedAt = time.Now()
	w.out = make(chan []byte, 1024)
	w.done = make(chan struct{})
	w.size = localSize()
	ptmx, err := pty.StartWithSize(w.cmd, &pty.Winsize{Cols: uint16(w.size.Cols), Rows: uint16(w.size.Rows)})
	if err != nil {
		fmt.Fprintln(os.Stderr, "ccr: não consegui abrir o pty:", err)
		return 1
	}
	w.ptmx = ptmx
	defer ptmx.Close()

	old, err := term.MakeRaw(int(os.Stdin.Fd()))
	if err == nil {
		defer term.Restore(int(os.Stdin.Fd()), old)
	}

	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGWINCH, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT)
	defer signal.Stop(sigs)
	go func() {
		for s := range sigs {
			switch s {
			case syscall.SIGWINCH:
				w.mu.Lock()
				w.remote = false
				w.setPty(localSize())
				sz := w.size
				w.mu.Unlock()
				w.sendJSON(fResize, sz)
			case syscall.SIGINT, syscall.SIGQUIT:
				// Em modo raw o Ctrl+C chega como byte; sinais externos repassamos.
				_ = w.cmd.Process.Signal(s)
			default:
				_ = w.cmd.Process.Signal(s)
			}
		}
	}()

	go w.hubLoop()
	go w.hubWriter()

	// teclado local -> claude
	go func() { _, _ = io.Copy(ptmx, os.Stdin) }()

	// claude -> tela local + hub
	buf := make([]byte, 32*1024)
	for {
		n, err := ptmx.Read(buf)
		if n > 0 {
			_, _ = os.Stdout.Write(buf[:n])
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			if m := reTitle.FindAllSubmatch(chunk, -1); len(m) > 0 {
				w.mu.Lock()
				w.title = string(m[len(m)-1][1])
				w.mu.Unlock()
			}
			select {
			case w.out <- chunk:
			default:
				w.mu.Lock()
				w.dropped = true
				w.mu.Unlock()
			}
		}
		if err != nil {
			break
		}
	}
	code := exitCode(w.cmd.Wait())
	w.sendJSON(fExit, map[string]int{"code": code})
	close(w.done)
	time.Sleep(50 * time.Millisecond)
	return code
}

func (w *wrapper) sendJSON(t byte, v any) {
	w.mu.Lock()
	h := w.hub
	w.mu.Unlock()
	if h == nil {
		return
	}
	b, _ := json.Marshal(v)
	_ = h.write(t, b)
}

// hubWriter manda a saída do terminal para o hub (descarta se o hub não estiver ligado).
func (w *wrapper) hubWriter() {
	for {
		select {
		case <-w.done:
			return
		case chunk := <-w.out:
			w.mu.Lock()
			h := w.hub
			w.mu.Unlock()
			if h == nil {
				continue
			}
			if err := h.write(fOutput, chunk); err != nil {
				w.dropHub()
				continue
			}
			w.mu.Lock()
			needRedraw := w.dropped && len(w.out) == 0
			if needRedraw {
				w.dropped = false
			}
			w.mu.Unlock()
			if needRedraw {
				w.redraw()
			}
		}
	}
}

func (w *wrapper) dropHub() {
	w.mu.Lock()
	if w.hubConn != nil {
		_ = w.hubConn.Close()
	}
	w.hub, w.hubConn = nil, nil
	w.mu.Unlock()
}

// redraw faz o claude redesenhar a tela mudando o tamanho do pty por um instante.
func (w *wrapper) redraw() {
	w.mu.Lock()
	s := w.size
	w.mu.Unlock()
	_ = pty.Setsize(w.ptmx, &pty.Winsize{Cols: uint16(max(s.Cols-1, 20)), Rows: uint16(s.Rows)})
	time.Sleep(60 * time.Millisecond)
	w.mu.Lock()
	_ = pty.Setsize(w.ptmx, &pty.Winsize{Cols: uint16(w.size.Cols), Rows: uint16(w.size.Rows)})
	w.mu.Unlock()
}

func (w *wrapper) hubLoop() {
	host, _ := os.Hostname()
	cwd, _ := os.Getwd()
	for {
		select {
		case <-w.done:
			return
		default:
		}
		conn, err := net.DialTimeout("unix", socketPath(), time.Second)
		if err != nil {
			select {
			case <-w.done:
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		fw := &frameWriter{w: conn}
		w.mu.Lock()
		sz := w.size
		title := w.title
		w.mu.Unlock()
		hello := Hello{Title: title,
			ID: w.id, Account: w.account, ConfigDir: os.Getenv("CLAUDE_CONFIG_DIR"),
			Cwd: cwd, Pid: w.cmd.Process.Pid, Cmd: w.args, Host: host,
			Started: w.startedAt.UnixMilli(), Cols: sz.Cols, Rows: sz.Rows,
		}
		b, _ := json.Marshal(hello)
		if fw.write(fHello, b) != nil {
			conn.Close()
			continue
		}
		w.mu.Lock()
		w.hub, w.hubConn = fw, conn
		w.mu.Unlock()
		// A tela atual não foi vista pelo hub: redesenha para ele receber tudo.
		if time.Since(w.startedAt) > 2*time.Second {
			go w.redraw()
		}

		r := bufio.NewReader(conn)
		for {
			t, p, err := readFrame(r)
			if err != nil {
				break
			}
			switch t {
			case fInput:
				_, _ = w.ptmx.Write(p)
			case fRedraw:
				go w.redraw()
			case fResize:
				var s Size
				if json.Unmarshal(p, &s) != nil {
					continue
				}
				w.mu.Lock()
				if s.Cols <= 0 || s.Rows <= 0 {
					w.remote = false
					s = localSize()
				} else {
					w.remote = true
					s.Cols = min(max(s.Cols, 20), 500)
					s.Rows = min(max(s.Rows, 5), 300)
				}
				w.setPty(s)
				w.mu.Unlock()
				w.sendJSON(fResize, s)
			}
		}
		w.dropHub()
	}
}
