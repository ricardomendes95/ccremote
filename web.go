package main

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

//go:embed web
var webFS embed.FS

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self' ws: wss:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// sameOrigin barra requisições de outros sites (CSRF / WebSocket entre sites).
func sameOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return r.Method == http.MethodGet
	}
	u, err := url.Parse(o)
	if err != nil {
		return false
	}
	return u.Host == r.Host || (r.Header.Get("X-Forwarded-Host") != "" && u.Host == r.Header.Get("X-Forwarded-Host"))
}

func (h *Hub) routes() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", http.FileServer(http.FS(sub)))

	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"auth": h.auth.check(r), "configured": h.auth.configured(), "version": version})
	})

	mux.HandleFunc("POST /api/login", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "origem inválida", 403)
			return
		}
		var body struct{ Username, Password string }
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
			http.Error(w, "json inválido", 400)
			return
		}
		tok, wait, ok := h.auth.login(r, body.Username, body.Password)
		if wait > 0 {
			writeJSON(w, 429, map[string]any{"error": "muitas tentativas", "retry_after": wait})
			return
		}
		if !ok {
			time.Sleep(400 * time.Millisecond)
			writeJSON(w, 401, map[string]any{"error": "usuário ou senha incorretos"})
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name: cookieName, Value: tok, Path: "/", HttpOnly: true, Secure: isHTTPS(r),
			SameSite: http.SameSiteStrictMode, MaxAge: int(tokenTTL.Seconds()),
		})
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("POST /api/logout", func(w http.ResponseWriter, r *http.Request) {
		if !sameOrigin(r) {
			http.Error(w, "origem inválida", 403)
			return
		}
		h.auth.logout(r)
		http.SetCookie(w, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true})
		writeJSON(w, 200, map[string]any{"ok": true})
	})

	mux.HandleFunc("GET /api/sessions", func(w http.ResponseWriter, r *http.Request) {
		if !h.auth.check(r) {
			writeJSON(w, 401, map[string]any{"error": "login necessário"})
			return
		}
		writeJSON(w, 200, h.list())
	})

	mux.HandleFunc("GET /ws/sessions/{id}", h.handleViewer)
	return securityHeaders(mux)
}

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 32 * 1024,
	CheckOrigin:     sameOrigin,
}

type clientMsg struct {
	Type   string `json:"type"`
	Data   string `json:"data"`
	Submit bool   `json:"submit"`
	Cols   int    `json:"cols"`
	Rows   int    `json:"rows"`
}

func (h *Hub) handleViewer(w http.ResponseWriter, r *http.Request) {
	if !h.auth.check(r) {
		http.Error(w, "login necessário", 401)
		return
	}
	s := h.get(r.PathValue("id"))
	if s == nil {
		http.Error(w, "sessão não encontrada", 404)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	v := &viewer{ch: make(chan viewerMsg, 512)}
	s.mu.Lock()
	meta := s.metaLocked()
	snapshot := append([]byte(nil), s.buf...)
	truncated := s.truncated
	s.viewers[v] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if _, ok := s.viewers[v]; ok {
			delete(s.viewers, v)
			close(v.ch)
		}
		s.mu.Unlock()
	}()

	// escritor: tudo que vai para o celular passa por aqui
	done := make(chan struct{})
	go func() {
		defer close(done)
		ping := time.NewTicker(25 * time.Second)
		defer ping.Stop()
		write := func(t int, b []byte) bool {
			_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
			return conn.WriteMessage(t, b) == nil
		}
		if !write(websocket.TextMessage, meta) || !write(websocket.BinaryMessage, snapshot) {
			conn.Close()
			return
		}
		if truncated {
			_ = s.send(fRedraw, nil)
		}
		for {
			select {
			case m, ok := <-v.ch:
				if !ok {
					conn.Close()
					return
				}
				t := websocket.BinaryMessage
				if m.text {
					t = websocket.TextMessage
				}
				if !write(t, m.data) {
					conn.Close()
					return
				}
			case <-ping.C:
				if !write(websocket.PingMessage, nil) {
					conn.Close()
					return
				}
			}
		}
	}()

	conn.SetReadLimit(1 << 20)
	for {
		_, data, err := conn.ReadMessage()
		if err != nil {
			break
		}
		var m clientMsg
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch m.Type {
		case "keys":
			_ = s.send(fInput, []byte(m.Data))
		case "text":
			h.sendText(s, m.Data, m.Submit)
		case "resize":
			b, _ := json.Marshal(Size{m.Cols, m.Rows})
			if s.send(fResize, b) == nil {
				s.mu.Lock()
				s.remoteSize = m.Cols > 0
				s.mu.Unlock()
			}
		case "redraw":
			_ = s.send(fRedraw, nil)
		}
	}
	conn.Close()
	<-done
}

// sendText digita o texto no claude como colagem e, se pedido, aperta Enter depois.
func (h *Hub) sendText(s *Session, text string, submit bool) {
	s.inputMu.Lock()
	defer s.inputMu.Unlock()
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if text != "" {
		s.mu.Lock()
		br := s.bracketed
		s.mu.Unlock()
		payload := text
		if br && strings.Contains(text, "\n") {
			payload = "\x1b[200~" + text + "\x1b[201~"
		} else if !br {
			payload = strings.ReplaceAll(text, "\n", "\r")
		}
		if s.send(fInput, []byte(payload)) != nil {
			return
		}
	}
	if submit {
		if text != "" {
			time.Sleep(150 * time.Millisecond)
		}
		_ = s.send(fInput, []byte("\r"))
	}
}
