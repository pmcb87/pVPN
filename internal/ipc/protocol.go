package ipc

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
)

// Request is a command from client to daemon.
type Request struct {
	Command string          `json:"command"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a reply from daemon to client.
type Response struct {
	OK    bool            `json:"ok"`
	Data  json.RawMessage `json:"data,omitempty"`
	Error string          `json:"error,omitempty"`
}

// Event is a push notification from daemon to client.
type Event struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

// --- Command parameter types ---

type LoginParams struct {
	Username string `json:"username"`
	Password string `json:"password"`
	TwoFA    string `json:"two_fa,omitempty"`
}

type ConnectParams struct {
	Server   string `json:"server"`             // server name, country code, or "fastest"
	Protocol string `json:"protocol,omitempty"` // "smart", "wireguard", "stealth"
	Mode     string `json:"mode,omitempty"`     // "tunnel" or "proxy"; empty = config default
	Profile  string `json:"profile,omitempty"`  // named profile; overrides server/protocol/mode
}

type SettingsSetParams struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// --- Response data types ---

type StatusData struct {
	State         string `json:"state"`
	Server        string `json:"server,omitempty"`
	ServerIP      string `json:"server_ip,omitempty"`
	Country       string `json:"country,omitempty"`
	EntryCountry  string `json:"entry_country,omitempty"`
	Protocol      string `json:"protocol,omitempty"`
	Mode          string `json:"mode,omitempty"`         // "tunnel" or "proxy"
	ProxySOCKS5   string `json:"proxy_socks5,omitempty"` // SOCKS5 listener address (proxy mode)
	ProxyHTTP     string `json:"proxy_http,omitempty"`   // HTTP proxy listener address (proxy mode)
	Duration      int64  `json:"duration_sec,omitempty"` // seconds connected
	RxBytes       int64  `json:"rx_bytes,omitempty"`
	TxBytes       int64  `json:"tx_bytes,omitempty"`
	Handshake     int64  `json:"handshake_epoch,omitempty"`
	ForwardedPort uint16 `json:"forwarded_port,omitempty"`
	// ForwardedProto is what the mapping actually covers ("TCP+UDP" or
	// "UDP"). Empty when there is no live mapping. The UI must not claim
	// a protocol the gateway did not grant.
	ForwardedProto string `json:"forwarded_proto,omitempty"`
	// PortForwardLocal is the proxy-mode relay's local-delivery health:
	// "relaying", "no-local-listener", or "" (tunnel mode / no forwarding).
	PortForwardLocal string `json:"port_forward_local,omitempty"`
	Username         string `json:"username,omitempty"`
	PlanName         string `json:"plan_name,omitempty"`

	// Live stats (M3). All optional: older daemons omit them and older
	// clients ignore them.
	RxRate      int64  `json:"rx_rate,omitempty"`      // bytes/s, averaged over 3 samples
	TxRate      int64  `json:"tx_rate,omitempty"`      // bytes/s
	LatencyMS   int64  `json:"latency_ms,omitempty"`   // DNS probe RTT to tunnel DNS
	ExitIP      string `json:"exit_ip,omitempty"`      // connected server's listed exit IP (kept for back-compat; no longer rendered)
	ProxyActive int    `json:"proxy_active,omitempty"` // open proxied connections (proxy mode)

	// Live-probed IPs (observed via Proton /vpn/v1/location). All optional.
	YourIP           string `json:"your_ip,omitempty"`             // real IP (direct path, or pre-connect capture in tunnel mode)
	VPNIP            string `json:"vpn_ip,omitempty"`              // observed VPN egress IP
	YourIPPreConnect bool   `json:"your_ip_pre_connect,omitempty"` // YourIP was captured before connect (tunnel mode)
	IPProbing        bool   `json:"ip_probing,omitempty"`          // an initial IP probe is in flight ("checking…")
	// IPStats marks a daemon that supports the live-probed IP rows. A version-
	// skewed older daemon omits it, so the TUI can gate the rows on it and not
	// show permanent "—" rows against a daemon that never reports IPs. Set true
	// whenever this daemon reports a connected status.
	IPStats bool `json:"ip_stats,omitempty"`
}

type ServerEntry struct {
	Name     string `json:"name"`
	Country  string `json:"country"`
	City     string `json:"city,omitempty"`
	Load     int    `json:"load"`
	Tier     int    `json:"tier"`
	Features int    `json:"features"`
	Online   bool   `json:"online"`
}

type ServersData struct {
	Servers []ServerEntry `json:"servers"`
}

// --- Event data types ---

type StateChangedData struct {
	State        string `json:"state"`
	Server       string `json:"server,omitempty"`
	Country      string `json:"country,omitempty"`
	EntryCountry string `json:"entry_country,omitempty"`
	Error        string `json:"error,omitempty"`
}

type StatsUpdateData struct {
	RxBytes   int64 `json:"rx_bytes"`
	TxBytes   int64 `json:"tx_bytes"`
	Handshake int64 `json:"handshake_epoch"`
	// Live stats (M3); optional so older clients/daemons interoperate.
	RxRate    int64 `json:"rx_rate,omitempty"`
	TxRate    int64 `json:"tx_rate,omitempty"`
	LatencyMS int64 `json:"latency_ms,omitempty"`
}

type LogData struct {
	Message string `json:"message"`
}

// --- Wire protocol helpers ---
// Each message is a single JSON line terminated by \n.

// WriteJSON writes a JSON-encoded message followed by newline.
func WriteJSON(w io.Writer, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}
	data = append(data, '\n')
	_, err = w.Write(data)
	return err
}

// ReadJSON reads a newline-delimited JSON message.
func ReadJSON(r *bufio.Reader, v interface{}) error {
	line, err := r.ReadBytes('\n')
	if err != nil {
		return err
	}
	return json.Unmarshal(line, v)
}

// Conn wraps a net.Conn with buffered reading and JSON helpers.
type Conn struct {
	Raw    net.Conn
	Reader *bufio.Reader
}

func NewConn(c net.Conn) *Conn {
	return &Conn{Raw: c, Reader: bufio.NewReader(c)}
}

func (c *Conn) SendRequest(req *Request) error {
	return WriteJSON(c.Raw, req)
}

func (c *Conn) ReadResponse() (*Response, error) {
	var resp Response
	if err := ReadJSON(c.Reader, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *Conn) SendResponse(resp *Response) error {
	return WriteJSON(c.Raw, resp)
}

func (c *Conn) SendEvent(evt *Event) error {
	return WriteJSON(c.Raw, evt)
}

func (c *Conn) Close() error {
	return c.Raw.Close()
}

// MarshalData is a helper to marshal a struct into json.RawMessage.
func MarshalData(v interface{}) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}
