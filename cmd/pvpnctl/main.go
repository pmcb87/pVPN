package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/YourDoritos/pvpn/internal/config"
	"github.com/YourDoritos/pvpn/internal/ipc"
)

// version is injected at build time via -ldflags "-X main.version=...".
// Defaults to "dev" for local builds without the flag.
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	// Handle version/help before dialing the daemon so they work even
	// when pvpnd isn't running.
	switch os.Args[1] {
	case "-v", "--version", "version":
		fmt.Printf("pvpnctl %s\n", version)
		return
	case "-h", "--help", "help":
		usage()
		return
	case "profiles":
		// Reads the config directly; works when pvpnd is down.
		cmdProfiles()
		return
	}

	// Parse and validate connect arguments before dialing so a bad flag
	// is reported even when pvpnd isn't running.
	var connOpts connectOpts
	if os.Args[1] == "connect" {
		var perr error
		connOpts, perr = parseConnectArgs(os.Args[2:])
		if perr != nil {
			fmt.Fprintln(os.Stderr, perr)
			os.Exit(1)
		}
	}

	client, err := ipc.Dial()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Cannot connect to pvpnd: %v\n", err)
		fmt.Fprintf(os.Stderr, "Is the daemon running? Start it with: sudo pvpnd\n")
		os.Exit(1)
	}
	defer client.Close()

	switch os.Args[1] {
	case "status":
		cmdStatus(client)
	case "connect":
		cmdConnect(client, connOpts)
	case "disconnect":
		cmdDisconnect(client)
	case "servers":
		cmdServers(client)
	case "login":
		cmdLogin(client)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", os.Args[1])
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Println("Usage: pvpnctl <command> [args]")
	fmt.Println()
	fmt.Println("Commands:")
	fmt.Println("  status                  Show VPN connection status")
	fmt.Println("  connect [server]        Connect to a server (name, country, or 'fastest')")
	fmt.Println("  connect --profile <n>   Connect using a saved profile (overrides server/protocol/mode flags)")
	fmt.Println("  disconnect              Disconnect from VPN")
	fmt.Println("  servers                 List available servers")
	fmt.Println("  profiles                List saved connection profiles")
	fmt.Println("  login <user> <pass>     Login to Proton account")
	fmt.Println("  version                 Print pvpnctl version and exit")
	fmt.Println("  help                    Show this help message")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Println("  --protocol <p>          Protocol: smart, wireguard, stealth")
	fmt.Println("  --mode <m>              Connection mode: tunnel, proxy (default: from config)")
	fmt.Println("  --profile <name>        Connect using a saved profile (see 'pvpnctl profiles')")
	fmt.Println("  --format waybar         Output status in waybar JSON format")
	fmt.Println("  --json                  Output status as JSON (status)")
	fmt.Println("  -v, --version           Print version and exit")
	fmt.Println("  -h, --help              Show this help message")
}

func cmdStatus(client *ipc.Client) {
	status, err := client.Status()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Check for JSON output
	for _, arg := range os.Args[2:] {
		if arg == "--json" {
			out, err := formatStatusJSON(status)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			fmt.Println(out)
			return
		}
	}

	// Check for waybar format
	for _, arg := range os.Args[2:] {
		if arg == "--format" || arg == "waybar" {
			outputWaybar(status)
			return
		}
	}

	switch status.State {
	case "Connected":
		fmt.Printf("Status:   Connected\n")
		fmt.Printf("Server:   %s\n", status.Server)
		fmt.Printf("Country:  %s\n", status.Country)
		fmt.Printf("IP:       %s\n", status.ServerIP)
		fmt.Printf("Protocol: %s\n", status.Protocol)
		mode := status.Mode
		if mode == "" {
			mode = "tunnel" // older daemons omit the mode
		}
		fmt.Printf("Mode:     %s\n", mode)
		fmt.Printf("Duration: %s\n", formatDuration(status.Duration))
		fmt.Printf("Upload:   %s\n", formatBytes(status.TxBytes))
		fmt.Printf("Download: %s\n", formatBytes(status.RxBytes))
		if status.ForwardedPort != 0 {
			line := fmt.Sprintf("Port fwd: %d", status.ForwardedPort)
			if status.ForwardedProto != "" {
				line += " (" + status.ForwardedProto + ")"
			}
			switch status.PortForwardLocal {
			case "relaying":
				line += " — relaying to 127.0.0.1:" + fmt.Sprint(status.ForwardedPort)
			case "no-local-listener":
				line += " — nothing listening on 127.0.0.1:" + fmt.Sprint(status.ForwardedPort)
			}
			fmt.Printf("%s\n", line)
		}
		if status.Mode == "proxy" {
			fmt.Println()
			fmt.Println("Proxy:")
			fmt.Printf("  SOCKS5: %s\n", status.ProxySOCKS5)
			if status.ProxyHTTP != "" {
				fmt.Printf("  HTTP:   %s\n", status.ProxyHTTP)
			}
			fmt.Printf("  Use socks5h://%s (DNS resolved through the tunnel)\n", status.ProxySOCKS5)
			fmt.Println("  Kill switch: n/a (proxy mode)")
		}
	case "Connecting", "Reconnecting":
		fmt.Printf("Status: %s...\n", status.State)
		if status.Server != "" {
			fmt.Printf("Server: %s\n", status.Server)
		}
	case "not_authenticated":
		fmt.Println("Status: Not logged in")
		fmt.Println("Run: pvpnctl login <username> <password>")
	default:
		fmt.Printf("Status: %s\n", status.State)
	}
}

// formatStatusJSON renders the full daemon status as indented JSON.
func formatStatusJSON(status *ipc.StatusData) (string, error) {
	data, err := json.MarshalIndent(status, "", "  ")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func cmdProfiles() {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Print(renderProfiles(cfg))
}

// renderProfiles lists the configured profiles (name, target, filters and
// overrides) followed by any load-time warnings for skipped profiles.
func renderProfiles(cfg *config.Config) string {
	var b strings.Builder
	if len(cfg.Profiles) == 0 {
		b.WriteString("No profiles configured.\n")
	}
	for _, p := range cfg.Profiles {
		fmt.Fprintf(&b, "%s\n", p.Name)
		fmt.Fprintf(&b, "  target:    %s\n", p.Target)
		if len(p.Filters) > 0 {
			fmt.Fprintf(&b, "  filters:   %s\n", strings.Join(p.Filters, ","))
		}
		var ov []string
		if p.Mode != "" {
			ov = append(ov, "mode="+p.Mode)
		}
		if p.Protocol != "" {
			ov = append(ov, "protocol="+p.Protocol)
		}
		if p.Netshield != nil {
			ov = append(ov, fmt.Sprintf("netshield=%d", *p.Netshield))
		}
		if p.PortForwarding != nil {
			ov = append(ov, fmt.Sprintf("port_forwarding=%t", *p.PortForwarding))
		}
		if p.Killswitch != nil {
			ov = append(ov, fmt.Sprintf("killswitch=%t", *p.Killswitch))
		}
		if len(ov) > 0 {
			fmt.Fprintf(&b, "  overrides: %s\n", strings.Join(ov, " "))
		}
	}
	if len(cfg.ProfileWarnings) > 0 {
		b.WriteString("\nWARNINGS (profiles skipped):\n")
		for _, w := range cfg.ProfileWarnings {
			key := ""
			if w.Key != "" {
				key = " key " + w.Key + ":"
			}
			fmt.Fprintf(&b, "  profile %q%s %s\n", w.Profile, key, w.Reason)
		}
	}
	return b.String()
}

func outputWaybar(status *ipc.StatusData) {
	wb := map[string]interface{}{
		"text":    "",
		"tooltip": "pVPN: Disconnected",
		"class":   "disconnected",
	}

	switch status.State {
	case "Connected":
		wb["text"] = fmt.Sprintf("󰌾 %s", status.Country)
		wb["tooltip"] = fmt.Sprintf("pVPN: %s (%s)\n%s | ↑%s ↓%s",
			status.Server, status.Protocol,
			formatDuration(status.Duration),
			formatBytes(status.TxBytes), formatBytes(status.RxBytes))
		wb["class"] = "connected"
	case "Connecting", "Reconnecting":
		wb["text"] = "󰌾 ..."
		wb["tooltip"] = fmt.Sprintf("pVPN: %s", status.State)
		wb["class"] = "connecting"
	case "Disconnected":
		wb["text"] = "󰦞"
		wb["tooltip"] = "pVPN: Disconnected"
		wb["class"] = "disconnected"
	}

	data, _ := json.Marshal(wb)
	fmt.Println(string(data))
}

// connectOpts holds the parsed arguments of the connect command.
type connectOpts struct {
	server   string
	protocol string
	mode     string // "", "tunnel" or "proxy"; "" means use the daemon's config default
	profile  string // saved profile name; "" means a plain connect
}

// parseConnectArgs parses the arguments following "connect".
func parseConnectArgs(args []string) (connectOpts, error) {
	opts := connectOpts{server: "fastest"}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--protocol":
			if i+1 < len(args) {
				opts.protocol = args[i+1]
				i++
			}
		case "--mode":
			v := ""
			if i+1 < len(args) {
				v = args[i+1]
				i++
			}
			if v != "proxy" && v != "tunnel" {
				return opts, fmt.Errorf("invalid --mode %q (want tunnel or proxy)", v)
			}
			opts.mode = v
		case "--profile":
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
				return opts, fmt.Errorf("--profile requires a profile name")
			}
			opts.profile = args[i+1]
			i++
		default:
			if !strings.HasPrefix(args[i], "-") {
				opts.server = args[i]
			}
		}
	}
	return opts, nil
}

func cmdConnect(client *ipc.Client, opts connectOpts) {
	if opts.profile != "" {
		fmt.Printf("Connecting via profile %q...\n", opts.profile)
	} else {
		fmt.Printf("Connecting to %s...\n", opts.server)
	}
	if err := client.Connect(opts.server, opts.protocol, opts.mode, opts.profile); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Connection initiated. Use 'pvpnctl status' to check.")
}

func cmdDisconnect(client *ipc.Client) {
	if err := client.Disconnect(); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Disconnected.")
}

func cmdServers(client *ipc.Client) {
	data, err := client.Servers()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Filter by country if specified
	country := ""
	if len(os.Args) > 2 {
		country = strings.ToUpper(os.Args[2])
	}

	fmt.Printf("%-14s %-4s %5s  %s\n", "NAME", "CC", "LOAD", "FEATURES")
	fmt.Println(strings.Repeat("-", 50))

	for _, s := range data.Servers {
		if !s.Online {
			continue
		}
		if country != "" && s.Country != country {
			continue
		}
		fmt.Printf("%-14s %-4s %4d%%  %s\n", s.Name, s.Country, s.Load, featureStr(s.Features))
	}
}

func cmdLogin(client *ipc.Client) {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "Usage: pvpnctl login <username> <password> [2fa-code]")
		os.Exit(1)
	}
	username := os.Args[2]
	password := os.Args[3]
	twoFA := ""
	if len(os.Args) > 4 {
		twoFA = os.Args[4]
	}

	if err := client.Login(username, password, twoFA); err != nil {
		if err.Error() == "2fa_required" {
			fmt.Fprintln(os.Stderr, "2FA required. Run: pvpnctl login <user> <pass> <2fa-code>")
			os.Exit(1)
		}
		fmt.Fprintf(os.Stderr, "Login failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Logged in successfully.")
}

func featureStr(features int) string {
	var parts []string
	if features&4 != 0 {
		parts = append(parts, "P2P")
	}
	if features&8 != 0 {
		parts = append(parts, "Stream")
	}
	if features&2 != 0 {
		parts = append(parts, "Tor")
	}
	if features&1 != 0 {
		parts = append(parts, "SC")
	}
	return strings.Join(parts, ",")
}

func formatDuration(sec int64) string {
	d := time.Duration(sec) * time.Second
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	s := int(d.Seconds()) % 60
	if h > 0 {
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatBytes(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(1<<10))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
