// ccr: mostra no celular as sessões do Claude Code abertas neste PC,
// de qualquer conta (CLAUDE_CONFIG_DIR), e deixa mandar comandos por lá.
//
//	ccr run [--account NOME] -- claude [args]   envolve uma sessão (use nos aliases)
//	ccr hub                                      serviço central + app (PWA)
//	ccr passwd                                   define usuário e senha do app
//	ccr status                                   lista as sessões conhecidas pelo hub
package main

import (
	"fmt"
	"os"
)

const version = "0.1.0"

func usage() {
	fmt.Fprint(os.Stderr, `ccr `+version+` — Claude Code no celular

uso:
  ccr run [--account NOME] -- claude [args...]   abre o claude visível no app
  ccr hub [--listen 127.0.0.1:7878]              serviço central e app web
  ccr passwd                                     define usuário e senha do app
  ccr status                                     sessões abertas agora
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "run":
		os.Exit(cmdRun(os.Args[2:]))
	case "hub":
		os.Exit(cmdHub(os.Args[2:]))
	case "passwd":
		os.Exit(cmdPasswd(os.Args[2:]))
	case "status":
		os.Exit(cmdStatus(os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
}
