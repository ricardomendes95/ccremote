package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"sync"
	"time"
)

const (
	fList         byte = 7 // ccr status -> hub: pede a lista; hub responde JSON
	bufCap             = 2 << 20
	endedKeep          = 30 * time.Minute
	workingWindow      = 2500 * time.Millisecond
)

var (
	reTitle    = regexp.MustCompile(`\x1b\][02];([^\x07\x1b]*)(?:\x07|\x1b\\)`)
	bracketOn  = []byte("\x1b[?2004h")
	bracketOff = []byte("\x1b[?2004l")
)

type viewerMsg struct {
	text bool
	data []byte
}

type viewer struct {
	ch chan viewerMsg
}

type Session struct {
	Hello
	mu         sync.Mutex
	inputMu    sync.Mutex
	buf        []byte
	truncated  bool
	title      string
	bracketed  bool
	remoteSize bool
	lastOutput time.Time
	connected  bool
	exited     bool
	exitCode   int
	endedAt    time.Time
	fw         *frameWriter
	viewers    map[*viewer]struct{}
}

type SessionInfo struct {
	ID         string   `json:"id"`
	Account    string   `json:"account"`
	Cwd        string   `json:"cwd"`
	Title      string   `json:"title"`
	Host       string   `json:"host"`
	Pid        int      `json:"pid"`
	Cmd        []string `json:"cmd"`
	Started    int64    `json:"started"`
	Cols       int      `json:"cols"`
	Rows       int      `json:"rows"`
	LastOutput int64    `json:"last_output"`
	State      string   `json:"state"` // working | idle | ended
	ExitCode   int      `json:"exit_code"`
	RemoteSize bool     `json:"remote_size"`
	Viewers    int      `json:"viewers"`
}

func (s *Session) info() SessionInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := "idle"
	switch {
	case s.exited || !s.connected:
		st = "ended"
	case time.Since(s.lastOutput) < workingWindow:
		st = "working"
	}
	return SessionInfo{
		ID: s.ID, Account: s.Account, Cwd: s.Cwd, Title: s.title, Host: s.Host, Pid: s.Pid, Cmd: s.Cmd,
		Started: s.Started, Cols: s.Cols, Rows: s.Rows, LastOutput: s.lastOutput.UnixMilli(),
		State: st, ExitCode: s.exitCode, RemoteSize: s.remoteSize, Viewers: len(s.viewers),
	}
}

// broadcast precisa ser chamado com s.mu travado.
func (s *Session) broadcastLocked(m viewerMsg) {
	for v := range s.viewers {
		select {
		case v.ch <- m:
		default:
			// celular lento: derruba; ele reconecta e recebe o buffer de novo.
			close(v.ch)
			delete(s.viewers, v)
		}
	}
}

func (s *Session) metaLocked() []byte {
	st := "live"
	if s.exited || !s.connected {
		st = "ended"
	}
	b, _ := json.Marshal(map[string]any{
		"type": "meta", "cols": s.Cols, "rows": s.Rows, "title": s.title,
		"state": st, "exit_code": s.exitCode, "remote_size": s.remoteSize,
	})
	return b
}

func (s *Session) send(t byte, p []byte) error {
	s.mu.Lock()
	fw := s.fw
	ok := s.connected && !s.exited
	s.mu.Unlock()
	if !ok || fw == nil {
		return fmt.Errorf("sessão encerrada")
	}
	return fw.write(t, p)
}

type Hub struct {
	mu       sync.Mutex
	sessions map[string]*Session
	auth     *Auth
}

func cmdHub(args []string) int {
	fs := flag.NewFlagSet("hub", flag.ExitOnError)
	cfg, _ := loadConfig()
	def := cfg.Listen
	if def == "" {
		def = "127.0.0.1:7878"
	}
	listen := fs.String("listen", def, "endereço HTTP do app")
	_ = fs.Parse(args)

	if err := os.MkdirAll(stateDir(), 0o700); err != nil {
		log.Fatal(err)
	}
	h := &Hub{sessions: map[string]*Session{}, auth: newAuth()}

	sock := socketPath()
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		log.Fatalf("já existe um hub rodando em %s", sock)
	}
	_ = os.Remove(sock)
	ln, err := net.Listen("unix", sock)
	if err != nil {
		log.Fatal(err)
	}
	_ = os.Chmod(sock, 0o600)
	go h.acceptWrappers(ln)
	go h.janitor()

	if _, err := loadConfig(); err != nil {
		log.Printf("AVISO: senha ainda não definida — rode `ccr passwd`")
	}
	srv := &http.Server{
		Addr:              *listen,
		Handler:           h.routes(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	log.Printf("ccr hub %s: app em http://%s  socket %s", version, *listen, sock)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
	return 0
}

func (h *Hub) janitor() {
	for range time.Tick(time.Minute) {
		h.mu.Lock()
		for id, s := range h.sessions {
			s.mu.Lock()
			old := (s.exited || !s.connected) && time.Since(s.endedAt) > endedKeep
			s.mu.Unlock()
			if old {
				delete(h.sessions, id)
			}
		}
		h.mu.Unlock()
	}
}

func (h *Hub) list() []SessionInfo {
	h.mu.Lock()
	ss := make([]*Session, 0, len(h.sessions))
	for _, s := range h.sessions {
		ss = append(ss, s)
	}
	h.mu.Unlock()
	out := make([]SessionInfo, 0, len(ss))
	for _, s := range ss {
		out = append(out, s.info())
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i].State == "ended") != (out[j].State == "ended") {
			return out[j].State == "ended"
		}
		return out[i].Started > out[j].Started
	})
	return out
}

func (h *Hub) get(id string) *Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[id]
}

func (h *Hub) acceptWrappers(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Printf("socket: %v", err)
			time.Sleep(time.Second)
			continue
		}
		go h.handleWrapper(c)
	}
}

func (h *Hub) handleWrapper(c net.Conn) {
	defer c.Close()
	r := bufio.NewReader(c)
	t, p, err := readFrame(r)
	if err != nil {
		return
	}
	fw := &frameWriter{w: c}
	if t == fList {
		b, _ := json.Marshal(h.list())
		_ = fw.write(fList, b)
		return
	}
	if t != fHello {
		return
	}
	var hello Hello
	if json.Unmarshal(p, &hello) != nil || hello.ID == "" {
		return
	}

	h.mu.Lock()
	s := h.sessions[hello.ID]
	if s == nil {
		s = &Session{viewers: map[*viewer]struct{}{}}
		h.sessions[hello.ID] = s
	}
	h.mu.Unlock()

	s.mu.Lock()
	s.Hello = hello
	if hello.Title != "" {
		s.title = hello.Title
	}
	s.fw = fw
	s.connected = true
	s.exited = false
	s.lastOutput = time.Now()
	s.broadcastLocked(viewerMsg{text: true, data: s.metaLocked()})
	s.mu.Unlock()
	log.Printf("sessão %s conectada (%s, %s)", hello.ID, hello.Account, hello.Cwd)

	for {
		t, p, err := readFrame(r)
		if err != nil {
			break
		}
		switch t {
		case fOutput:
			s.mu.Lock()
			s.buf = append(s.buf, p...)
			if len(s.buf) > bufCap {
				keep := bufCap * 3 / 4
				s.buf = append([]byte(nil), s.buf[len(s.buf)-keep:]...)
				s.truncated = true
			}
			s.lastOutput = time.Now()
			if m := reTitle.FindAllSubmatch(p, -1); len(m) > 0 {
				s.title = string(m[len(m)-1][1])
			}
			on, off := bytes.LastIndex(p, bracketOn), bytes.LastIndex(p, bracketOff)
			if on >= 0 || off >= 0 {
				s.bracketed = on > off
			}
			s.broadcastLocked(viewerMsg{data: p})
			s.mu.Unlock()
		case fResize:
			var sz Size
			if json.Unmarshal(p, &sz) == nil && sz.Cols > 0 {
				s.mu.Lock()
				s.Cols, s.Rows = sz.Cols, sz.Rows
				s.broadcastLocked(viewerMsg{text: true, data: s.metaLocked()})
				s.mu.Unlock()
			}
		case fExit:
			var e struct{ Code int }
			_ = json.Unmarshal(p, &e)
			s.mu.Lock()
			s.exited, s.exitCode, s.endedAt = true, e.Code, time.Now()
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	if s.fw == fw {
		s.connected = false
		s.fw = nil
		s.remoteSize = false
		if s.endedAt.Before(time.UnixMilli(s.Started)) || !s.exited {
			s.endedAt = time.Now()
		}
		s.broadcastLocked(viewerMsg{text: true, data: s.metaLocked()})
	}
	s.mu.Unlock()
	log.Printf("sessão %s desconectada", hello.ID)
}

func cmdStatus(args []string) int {
	c, err := net.DialTimeout("unix", socketPath(), time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "hub não está rodando:", err)
		return 1
	}
	defer c.Close()
	fw := &frameWriter{w: c}
	if err := fw.write(fList, nil); err != nil {
		return 1
	}
	_, p, err := readFrame(bufio.NewReader(c))
	if err != nil {
		return 1
	}
	var list []SessionInfo
	_ = json.Unmarshal(p, &list)
	if len(list) == 0 {
		fmt.Println("nenhuma sessão")
	}
	for _, s := range list {
		fmt.Printf("%s  %-8s %-8s %s  %s\n", s.ID, s.Account, s.State, s.Cwd, s.Title)
	}
	return 0
}
