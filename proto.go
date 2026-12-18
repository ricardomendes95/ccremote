package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"sync"
)

// Protocolo wrapper <-> hub (socket unix): [tipo:1][tamanho:4 BE][dados].
const (
	fHello   byte = 1 // wrapper->hub: JSON Hello
	fOutput  byte = 2 // wrapper->hub: bytes do terminal
	fInput   byte = 3 // hub->wrapper: bytes para o terminal
	fResize  byte = 4 // wrapper->hub: JSON {cols,rows} | hub->wrapper: JSON {cols,rows} (0,0 = volta ao tamanho do PC)
	fExit    byte = 5 // wrapper->hub: JSON {code}
	fRedraw  byte = 6 // hub->wrapper: pede para o claude redesenhar a tela
	maxFrame      = 16 << 20
)

type Hello struct {
	ID        string   `json:"id"`
	Account   string   `json:"account"`
	ConfigDir string   `json:"config_dir"`
	Cwd       string   `json:"cwd"`
	Pid       int      `json:"pid"`
	Cmd       []string `json:"cmd"`
	Host      string   `json:"host"`
	Started   int64    `json:"started"`
	Cols      int      `json:"cols"`
	Rows      int      `json:"rows"`
	Title     string   `json:"title,omitempty"`
}

type Size struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

type frameWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (f *frameWriter) write(t byte, p []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	var hdr [5]byte
	hdr[0] = t
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(p)))
	if _, err := f.w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := f.w.Write(p)
	return err
}

func readFrame(r *bufio.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxFrame {
		return 0, nil, fmt.Errorf("frame grande demais: %d", n)
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, err
	}
	return hdr[0], p, nil
}
