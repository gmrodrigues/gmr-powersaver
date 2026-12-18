# gmr-powersaver

Monitor de economia de bateria para Linux, empacotado como AppImage.

Feito para consumir praticamente nada: o monitor fica bloqueado num socket
netlink esperando o kernel avisar que o carregador foi plugado/desplugado
(0% de CPU em repouso, sem polling).

## O que ele faz

Ao **desplugar** da tomada:

- Reduz o brilho da tela (via logind, sem root)
- Desliga o Bluetooth (se configurado)
- Via helper de root: EPP da CPU → `power`, turbo boost desligado,
  Wi-Fi power save ligado

Ao **plugar** de volta: restaura o brilho e o Bluetooth anteriores e
reverte as configurações de CPU/Wi-Fi.

Um **conselheiro** acorda periodicamente (padrão: 15 min, só na bateria) e
notifica sugestões: processos consumindo muita CPU, brilho acima da meta,
Bluetooth ligado.

## Uso

```bash
# Use o AppImage pronto em dist/, ou compile com ./build.sh
chmod +x dist/powersaver-x86_64.AppImage

./dist/powersaver-x86_64.AppImage                  # monitora (loop)
./dist/powersaver-x86_64.AppImage --once           # aplica o modo atual e sai
./dist/powersaver-x86_64.AppImage --advise         # roda o conselheiro uma vez
./dist/powersaver-x86_64.AppImage --install-helper # instala o helper de root (1x, pede senha)
```

Para iniciar automaticamente no login, copie o `.desktop` de exemplo:

```bash
mkdir -p ~/.config/autostart
sed "s|Exec=.*|Exec=$PWD/dist/powersaver-x86_64.AppImage|" \
    AppDir/powersaver.desktop > ~/.config/autostart/powersaver.desktop
```

## Configuração

`~/.config/powersaver/config` (criado com valores padrão na primeira execução):

```
BRIGHTNESS_BATTERY_PCT=35   # brilho na bateria (0-100)
BLUETOOTH_ON_BATTERY=off    # desliga o bluetooth na bateria
RESTORE_ON_AC=1             # restaura brilho/bluetooth ao plugar
NOTIFY=1                    # notificações de desktop
ADVISOR_INTERVAL_MIN=15     # intervalo do conselheiro (0 = desliga)
ADVISOR_CPU_PCT=20          # %CPU mínimo para sugerir fechar um processo
```

Log em `~/.local/state/powersaver/powersaver.log` (quando iniciado com
redirecionamento) ou no stdout.

## Build

Requer Go ≥ 1.21 e curl. Sem dependências externas (só stdlib).

```bash
./build.sh
```

## Como funciona

- **Eventos**: socket netlink `NETLINK_KOBJECT_UEVENT`, filtra mensagens com
  `SUBSYSTEM=power_supply`, com debounce de 1s (o kernel dispara vários
  eventos por plug/unplug).
- **Brilho**: `busctl` → `org.freedesktop.login1.Session.SetBrightness`
  (permitido ao usuário da sessão ativa, sem root).
- **Bluetooth**: `bluetoothctl power on/off`.
- **Root**: `--install-helper` instala `/usr/local/libexec/powersaver-helper`
  (via pkexec) e uma regra sudoers `NOPASSWD` só para esse script, que ajusta
  EPP, turbo boost e Wi-Fi power save.
