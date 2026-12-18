# ccremote (`ccr`)

Mostra no celular todas as sessões do Claude Code abertas neste PC, de qualquer conta (`claude`, `claude-egoeimi`, …), e deixa mandar comandos por lá, como o remote-control oficial, mas juntando as contas.

## Como funciona

```
terminal do PC ── ccr run ── claude (num PTY)
                     │ socket unix (~/.local/state/ccremote/hub.sock)
                  ccr hub (systemd --user, 127.0.0.1:7878)
                     │ HTTPS via `tailscale serve`
                  celular (PWA)
```

- `ccr run -- claude`: abre o claude num PTY, mostra no terminal normalmente e espelha a tela no hub. Recebe do hub o que é digitado no celular. Se o hub estiver fora do ar, o claude funciona igual. Sem TTY (pipes, `-p`), roda direto, sem espelhar.
- A conta vem do `CLAUDE_CONFIG_DIR` (`~/.claude-egoeimi` → `egoeimi`; sem a variável → `claude`), ou de `--account NOME`.
- `ccr hub`: guarda as sessões (os últimos 2 MB de tela de cada uma), serve o app e protege tudo com usuário e senha.
- O app mostra a lista por conta, com o status (trabalhando, parada ou encerrada), e o terminal ao vivo (xterm.js). Ele tem caixa de mensagem, teclas especiais e os botões "Tamanho do celular" (o PTY passa a usar a tela do celular; volta ao tamanho do PC quando você redimensiona o terminal) e "Redesenhar".

## Instalação pela release

Baixe o binário da sua plataforma em [Releases](https://github.com/ricardomendes95/ccremote/releases) (`ccremote-<versão>-linux-amd64`, `linux-arm64` ou `darwin-arm64`; não há build para Windows), renomeie para `ccr` e instale:

```sh
chmod +x ccremote-*-linux-amd64 && install -m 755 ccremote-*-linux-amd64 ~/.local/bin/ccr
```

## Compilar

```sh
git clone https://github.com/ricardomendes95/ccremote && cd ccremote
go build -o ccr . && install -m 755 ccr ~/.local/bin/ccr
```

## Configuração



```sh
systemctl --user enable --now ccr-hub      # ~/.config/systemd/user/ccr-hub.service
ccr passwd                                 # usuário e senha do app (bcrypt, ~/.config/ccremote/config.json)
```

No `~/.zshrc` (o backup está em `~/.zshrc.bak-ccremote`):

```sh
alias claude="ccr run -- claude"
alias claude-egoeimi="CLAUDE_CONFIG_DIR=$HOME/.claude-egoeimi ccr run -- claude"
```

`CCR_DISABLE=1 claude` abre uma sessão sem espelhar. `ccr status` lista as sessões que o hub conhece.

## Acesso pelo celular (Tailscale dentro do WSL)

O WSL está em rede NAT, então o Tailscale roda **dentro do WSL**: o celular fala direto com ele, em casa ou fora, e nada fica exposto na internet.

```sh
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up                 # abre um link para entrar na sua conta Tailscale
sudo tailscale serve --bg 7878    # https://<máquina>.<tailnet>.ts.net → 127.0.0.1:7878
tailscale serve status            # mostra o endereço
```

No painel do Tailscale, ative o MagicDNS e os certificados HTTPS, se ele pedir. No celular: instale o app Tailscale, entre na mesma conta, abra o endereço `https://….ts.net` no Chrome e use "Adicionar à tela inicial".

## Segurança

- O hub só escuta em `127.0.0.1`. De fora, só se chega a ele pela sua tailnet.
- O login usa senha com bcrypt e cookie HttpOnly + SameSite=Strict, que vale 30 dias (o cookie é Secure em HTTPS). Tem verificação de Origin nas rotas POST e no WebSocket e cabeçalhos CSP.
- Bloqueio de tentativas: 5 erros em 15 min por origem, ou 15 no total, travam o login por 15 min.
- `ccr passwd` troca a senha e desconecta todos os logins.

## Próximas fases

2. Visão de chat a partir do `.jsonl` da sessão, hooks (Stop/Notification/PermissionRequest) para o status exato e notificações push.
3. Pareamento por QR code, sessão nova pelo celular (escolhendo conta e pasta) e `ccr attach` no PC.

## Licença

MIT, por Ricardo Mendes (veja `LICENSE`). O xterm.js em `web/vendor` também é MIT; o aviso está em `web/vendor/LICENSE-xterm.txt`.
