// powersaver — monitor de economia de bateria.
//
// Orientado a eventos: escuta uevents do kernel via netlink (sem polling)
// e aplica o modo economia ao desplugar, restaurando ao plugar.
// Um conselheiro acorda periodicamente (só na bateria) para sugerir ações.
package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const helperPath = "/usr/local/libexec/powersaver-helper"

// helperScript é instalado uma única vez com --install-helper (via pkexec).
// Cobre as ações que exigem root: EPP, turbo boost e Wi-Fi power save.
const helperScript = `#!/bin/bash
set -u
set_epp() {
    for f in /sys/devices/system/cpu/cpu*/cpufreq/energy_performance_preference; do
        [ -w "$f" ] && echo "$1" > "$f"
    done
}
set_turbo() {
    if [ -w /sys/devices/system/cpu/intel_pstate/no_turbo ]; then
        echo $(( 1 - $1 )) > /sys/devices/system/cpu/intel_pstate/no_turbo
    elif [ -w /sys/devices/system/cpu/cpufreq/boost ]; then
        echo "$1" > /sys/devices/system/cpu/cpufreq/boost
    fi
}
set_wifi() {
    command -v iw >/dev/null 2>&1 || return 0
    local iface
    iface="$(iw dev 2>/dev/null | awk '/Interface/{print $2; exit}')"
    [ -n "$iface" ] && iw dev "$iface" set power_save "$1" 2>/dev/null
}
case "${1:-}" in
    battery) set_epp power; set_turbo 0; set_wifi on ;;
    ac)      set_epp balance_performance; set_turbo 1; set_wifi off ;;
    *) exit 1 ;;
esac
`

type Config struct {
	BrightnessBatteryPct int
	BluetoothOnBattery   bool // false = desliga na bateria
	RestoreOnAC          bool
	Notify               bool
	AdvisorIntervalMin   int
	AdvisorCPUPct        int // %CPU acima do qual um processo vira sugestão
}

var (
	configDir  = filepath.Join(xdg("XDG_CONFIG_HOME", ".config"), "powersaver")
	stateDir   = filepath.Join(xdg("XDG_STATE_HOME", ".local/state"), "powersaver")
	configPath = filepath.Join(configDir, "config")
)

func xdg(env, fallback string) string {
	if v := os.Getenv(env); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

func defaultConfig() Config {
	return Config{
		BrightnessBatteryPct: 35,
		BluetoothOnBattery:   false,
		RestoreOnAC:          true,
		Notify:               true,
		AdvisorIntervalMin:   15,
		AdvisorCPUPct:        20,
	}
}

func loadConfig() Config {
	cfg := defaultConfig()
	data, err := os.ReadFile(configPath)
	if err != nil {
		// Cria config padrão na primeira execução.
		os.MkdirAll(configDir, 0o755)
		os.WriteFile(configPath, []byte(`# Porcentagem de brilho na bateria (0-100)
BRIGHTNESS_BATTERY_PCT=35
# Desligar bluetooth na bateria (estado anterior é restaurado ao plugar): on/off
BLUETOOTH_ON_BATTERY=off
# Restaurar brilho/bluetooth anteriores ao plugar: 1/0
RESTORE_ON_AC=1
# Notificações de desktop: 1/0
NOTIFY=1
# Intervalo do conselheiro de economia, em minutos (0 = desliga)
ADVISOR_INTERVAL_MIN=15
# Sugerir fechar processos acima deste %CPU
ADVISOR_CPU_PCT=20
`), 0o644)
		return cfg
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch k {
		case "BRIGHTNESS_BATTERY_PCT":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 100 {
				cfg.BrightnessBatteryPct = n
			}
		case "BLUETOOTH_ON_BATTERY":
			cfg.BluetoothOnBattery = v != "off"
		case "RESTORE_ON_AC":
			cfg.RestoreOnAC = v != "0"
		case "NOTIFY":
			cfg.Notify = v != "0"
		case "ADVISOR_INTERVAL_MIN":
			if n, err := strconv.Atoi(v); err == nil && n >= 0 {
				cfg.AdvisorIntervalMin = n
			}
		case "ADVISOR_CPU_PCT":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				cfg.AdvisorCPUPct = n
			}
		}
	}
	return cfg
}

var cfg Config

func logf(format string, a ...any) {
	fmt.Printf("[powersaver] %s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, a...))
}

func notify(msg string) {
	if !cfg.Notify {
		return
	}
	exec.Command("notify-send", "-a", "powersaver", "-i", "battery", "powersaver", msg).Run()
}

// --- Estado de energia ---

func onAC() bool {
	dirs, _ := filepath.Glob("/sys/class/power_supply/*")
	for _, d := range dirs {
		typ, err1 := os.ReadFile(filepath.Join(d, "type"))
		online, err2 := os.ReadFile(filepath.Join(d, "online"))
		if err1 != nil || err2 != nil {
			continue
		}
		switch strings.TrimSpace(string(typ)) {
		case "Mains", "USB_ADP", "USB_ACA", "USB_C", "USB_DCP":
			if strings.TrimSpace(string(online)) == "1" {
				return true
			}
		}
	}
	return false
}

// --- Brilho (via logind, sem root) ---

func backlightDevice() string {
	dirs, _ := filepath.Glob("/sys/class/backlight/*")
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "max_brightness")); err == nil {
			return filepath.Base(d)
		}
	}
	return ""
}

func readInt(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	return n
}

func brightnessPct() int {
	dev := backlightDevice()
	if dev == "" {
		return -1
	}
	max := readInt("/sys/class/backlight/" + dev + "/max_brightness")
	if max == 0 {
		return -1
	}
	return readInt("/sys/class/backlight/"+dev+"/brightness") * 100 / max
}

func setBrightnessPct(pct int) {
	dev := backlightDevice()
	if dev == "" {
		return
	}
	max := readInt("/sys/class/backlight/" + dev + "/max_brightness")
	target := max * pct / 100
	exec.Command("busctl", "call", "org.freedesktop.login1",
		"/org/freedesktop/login1/session/auto",
		"org.freedesktop.login1.Session", "SetBrightness",
		"ssu", "backlight", dev, strconv.Itoa(target)).Run()
}

// --- Bluetooth (sem root) ---

func bluetoothPowered() bool {
	out, err := exec.Command("bluetoothctl", "show").Output()
	return err == nil && strings.Contains(string(out), "Powered: yes")
}

func setBluetooth(on bool) {
	arg := "off"
	if on {
		arg = "on"
	}
	exec.Command("bluetoothctl", "power", arg).Run()
}

// --- Helper de root (EPP, turbo, Wi-Fi) ---

func runHelper(mode string) {
	if _, err := os.Stat(helperPath); err != nil {
		return
	}
	exec.Command("sudo", "-n", helperPath, mode).Run()
}

// --- Aplicação dos modos ---

func applyBattery() {
	if cfg.RestoreOnAC {
		if pct := brightnessPct(); pct >= 0 {
			os.WriteFile(filepath.Join(stateDir, "brightness_ac"), []byte(strconv.Itoa(pct)), 0o644)
		}
		bt := "off"
		if bluetoothPowered() {
			bt = "on"
		}
		os.WriteFile(filepath.Join(stateDir, "bluetooth_ac"), []byte(bt), 0o644)
	}

	setBrightnessPct(cfg.BrightnessBatteryPct)
	logf("brilho -> %d%%", cfg.BrightnessBatteryPct)

	if !cfg.BluetoothOnBattery && bluetoothPowered() {
		setBluetooth(false)
		logf("bluetooth desligado")
	}

	runHelper("battery")
	notify(fmt.Sprintf("Na bateria: modo economia ativado (brilho %d%%)", cfg.BrightnessBatteryPct))
	logf("modo bateria aplicado")
}

func applyAC() {
	if cfg.RestoreOnAC {
		if b, err := os.ReadFile(filepath.Join(stateDir, "brightness_ac")); err == nil {
			if pct, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				setBrightnessPct(pct)
			}
		}
		if b, err := os.ReadFile(filepath.Join(stateDir, "bluetooth_ac")); err == nil {
			if strings.TrimSpace(string(b)) == "on" && !bluetoothPowered() {
				setBluetooth(true)
				logf("bluetooth religado")
			}
		}
	}

	runHelper("ac")
	notify("Na tomada: configurações restauradas")
	logf("modo tomada aplicado")
}

func applyCurrent() {
	if onAC() {
		applyAC()
	} else {
		applyBattery()
	}
}

// --- Conselheiro: sugestões periódicas (só na bateria) ---

type cpuSample struct {
	total uint64
	procs map[int]uint64
}

func readCPUSample() cpuSample {
	s := cpuSample{procs: map[int]uint64{}}
	if b, err := os.ReadFile("/proc/stat"); err == nil {
		fields := strings.Fields(strings.SplitN(string(b), "\n", 2)[0])
		for _, f := range fields[1:] {
			n, _ := strconv.ParseUint(f, 10, 64)
			s.total += n
		}
	}
	entries, _ := os.ReadDir("/proc")
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			continue
		}
		// comm fica entre parênteses e pode ter espaços; pega os campos após o último ')'
		idx := strings.LastIndexByte(string(b), ')')
		if idx < 0 {
			continue
		}
		fields := strings.Fields(string(b)[idx+1:])
		if len(fields) < 13 {
			continue
		}
		utime, _ := strconv.ParseUint(fields[11], 10, 64)
		stime, _ := strconv.ParseUint(fields[12], 10, 64)
		s.procs[pid] = utime + stime
	}
	return s
}

func commName(pid int) string {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return strconv.Itoa(pid)
	}
	return strings.TrimSpace(string(b))
}

// topCPUConsumers retorna os processos acima de threshold% de CPU,
// medidos numa janela curta. Custa ~1s de amostragem a cada intervalo.
func topCPUConsumers(threshold int) []string {
	s1 := readCPUSample()
	time.Sleep(time.Second)
	s2 := readCPUSample()

	totalDelta := s2.total - s1.total
	if totalDelta == 0 {
		return nil
	}
	nCPU := float64(runtime_NumCPU())
	self := os.Getpid()
	var out []string
	for pid, t2 := range s2.procs {
		if pid == self {
			continue
		}
		t1, ok := s1.procs[pid]
		if !ok {
			continue
		}
		pct := float64(t2-t1) * float64(nCPU) * 100 / float64(totalDelta)
		if pct >= float64(threshold) {
			out = append(out, fmt.Sprintf("%s (%.0f%% CPU)", commName(pid), pct))
		}
	}
	return out
}

func runtime_NumCPU() int {
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return 1
	}
	return strings.Count(string(b), "processor\t:")
}

// advise verifica desperdícios óbvios e notifica sugestões.
func advise() {
	if onAC() {
		return
	}
	var tips []string

	if pct := brightnessPct(); pct > cfg.BrightnessBatteryPct+15 {
		tips = append(tips, fmt.Sprintf("brilho em %d%% (meta: %d%%) — a tela é o maior consumidor", pct, cfg.BrightnessBatteryPct))
	}
	if bluetoothPowered() && !cfg.BluetoothOnBattery {
		tips = append(tips, "bluetooth ligado — desligue se não estiver usando")
	}
	for _, p := range topCPUConsumers(cfg.AdvisorCPUPct) {
		tips = append(tips, "processo consumindo: "+p+" — considere fechar")
	}
	if len(tips) > 0 {
		msg := strings.Join(tips, "\n")
		notify("Dicas de economia:\n" + msg)
		logf("conselheiro: %s", strings.Join(tips, "; "))
	}
}

func advisorLoop(stop <-chan struct{}) {
	if cfg.AdvisorIntervalMin <= 0 {
		return
	}
	t := time.NewTicker(time.Duration(cfg.AdvisorIntervalMin) * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			advise()
		}
	}
}

// --- Monitor de eventos (netlink uevent, sem polling) ---

const netlinkKObjectUevent = 15

func monitorLoop() error {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, netlinkKObjectUevent)
	if err != nil {
		return fmt.Errorf("netlink: %w", err)
	}
	defer syscall.Close(fd)
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}); err != nil {
		return fmt.Errorf("netlink bind: %w", err)
	}

	lastState := onAC()
	buf := make([]byte, 4096)
	for {
		n, err := syscall.Read(fd, buf)
		if err != nil {
			return err
		}
		if !strings.Contains(string(buf[:n]), "SUBSYSTEM=power_supply") {
			continue
		}
		// O kernel dispara vários eventos por plug/unplug; espera assentar.
		time.Sleep(time.Second)
		state := onAC()
		if state != lastState {
			lastState = state
			applyCurrent()
		}
	}
}

// --- Instalação do helper de root ---

func installHelper() error {
	tmp := filepath.Join(os.TempDir(), "powersaver-helper")
	if err := os.WriteFile(tmp, []byte(helperScript), 0o755); err != nil {
		return err
	}
	user := os.Getenv("USER")
	fmt.Println("Instalando helper de root (a senha será pedida uma única vez)...")
	cmd := exec.Command("pkexec", "bash", "-c",
		fmt.Sprintf("mkdir -p /usr/local/libexec && install -m 0755 %s %s && echo '%s ALL=(root) NOPASSWD: %s' > /etc/sudoers.d/powersaver && chmod 0440 /etc/sudoers.d/powersaver",
			tmp, helperPath, user, helperPath))
	cmd.Stdout, cmd.Stderr, cmd.Stdin = os.Stdout, os.Stderr, os.Stdin
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("instalação cancelada ou falhou: %w", err)
	}
	fmt.Println("Helper instalado em", helperPath)
	return nil
}

func main() {
	once := flag.Bool("once", false, "aplica o modo do estado atual e sai")
	adviseOnce := flag.Bool("advise", false, "roda o conselheiro uma vez e sai")
	install := flag.Bool("install-helper", false, "instala o helper de root (EPP, turbo, Wi-Fi)")
	flag.Parse()

	cfg = loadConfig()
	os.MkdirAll(stateDir, 0o755)

	switch {
	case *install:
		if err := installHelper(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	case *once:
		applyCurrent()
		return
	case *adviseOnce:
		advise()
		return
	}

	estado := "bateria"
	if onAC() {
		estado = "tomada"
	}
	logf("iniciando monitor (estado atual: %s)", estado)
	applyCurrent()

	stop := make(chan struct{})
	go advisorLoop(stop)

	if err := monitorLoop(); err != nil {
		fmt.Fprintln(os.Stderr, "monitor:", err)
		os.Exit(1)
	}
}
