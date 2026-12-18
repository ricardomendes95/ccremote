package main

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/crypto/bcrypt"
	"golang.org/x/term"
)

type Config struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
	// TokenEpoch muda a cada troca de senha: derruba todos os logins antigos.
	TokenEpoch string `json:"token_epoch"`
	Listen     string `json:"listen,omitempty"`
}

func configDir() string {
	if d := os.Getenv("CCR_CONFIG_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config", "ccremote")
}

func stateDir() string {
	if d := os.Getenv("CCR_STATE_DIR"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state", "ccremote")
}

func configPath() string { return filepath.Join(configDir(), "config.json") }
func socketPath() string { return filepath.Join(stateDir(), "hub.sock") }

func loadConfig() (Config, error) {
	var c Config
	b, err := os.ReadFile(configPath())
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

func saveConfig(c Config) error {
	if err := os.MkdirAll(configDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := configPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, configPath())
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func cmdPasswd(args []string) int {
	if !term.IsTerminal(int(syscall.Stdin)) {
		fmt.Fprintln(os.Stderr, "ccr passwd precisa de um terminal interativo")
		return 1
	}
	c, _ := loadConfig()
	def := c.Username
	if def == "" {
		def = os.Getenv("USER")
	}
	fmt.Printf("Usuário [%s]: ", def)
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	user := strings.TrimSpace(line)
	if user == "" {
		user = def
	}
	fmt.Print("Senha (mín. 10 caracteres): ")
	p1, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	if err != nil {
		return 1
	}
	if len(p1) < 10 {
		fmt.Fprintln(os.Stderr, "senha curta demais: use pelo menos 10 caracteres")
		return 1
	}
	fmt.Print("Repita a senha: ")
	p2, _ := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	if string(p1) != string(p2) {
		fmt.Fprintln(os.Stderr, "as senhas não conferem")
		return 1
	}
	h, err := bcrypt.GenerateFromPassword(p1, 12)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	c.Username = user
	c.PasswordHash = string(h)
	c.TokenEpoch = randHex(8)
	if err := saveConfig(c); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println("Senha salva. Logins antigos no celular foram desconectados.")
	return 0
}
