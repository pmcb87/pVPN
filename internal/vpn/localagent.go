package vpn

import (
	"fmt"
	"sync"
	"time"

	"github.com/ProtonVPN/go-vpn-lib/localAgent"
	"github.com/YourDoritos/pvpn/internal/api"
)

const (
	// LocalAgentHost is the address of the Local Agent on the VPN server.
	LocalAgentHost = "10.2.0.1:65432"

	// protonVPNRootCALegacy is Proton's original Local Agent root CA
	// (O=ProtonVPN AG), valid 2017-02-15 to 2027-02-15, SHA-256
	// D7:5C:87:A2:07:B3:47:F6:... Proton has migrated to a separate PKI
	// (protonVPNRootCA2019 + protonVPNIntermediateCA1); the new intermediate
	// does NOT chain to this root. It is kept in the trust bundle only so
	// servers still presenting the old chain keep working until it expires —
	// after 2027-02-15 it is an inert, ignored entry in the pool.
	protonVPNRootCALegacy = `-----BEGIN CERTIFICATE-----
MIIFozCCA4ugAwIBAgIBATANBgkqhkiG9w0BAQ0FADBAMQswCQYDVQQGEwJDSDEV
MBMGA1UEChMMUHJvdG9uVlBOIEFHMRowGAYDVQQDExFQcm90b25WUE4gUm9vdCBD
QTAeFw0xNzAyMTUxNDM4MDBaFw0yNzAyMTUxNDM4MDBaMEAxCzAJBgNVBAYTAkNI
MRUwEwYDVQQKEwxQcm90b25WUE4gQUcxGjAYBgNVBAMTEVByb3RvblZQTiBSb290
IENBMIICIjANBgkqhkiG9w0BAQEFAAOCAg8AMIICCgKCAgEAt+BsSsZg7+AuqTq7
vDbPzfygtl9f8fLJqO4amsyOXlI7pquL5IsEZhpWyJIIvYybqS4s1/T7BbvHPLVE
wlrq8A5DBIXcfuXrBbKoYkmpICGc2u1KYVGOZ9A+PH9z4Tr6OXFfXRnsbZToie8t
2Xjv/dZDdUDAqeW89I/mXg3k5x08m2nfGCQDm4gCanN1r5MT7ge56z0MkY3FFGCO
qRwspIEUzu1ZqGSTkG1eQiOYIrdOF5cc7n2APyvBIcfvp/W3cpTOEmEBJ7/14RnX
nHo0fcx61Inx/6ZxzKkW8BMdGGQF3tF6u2M0FjVN0lLH9S0ul1TgoOS56yEJ34hr
JSRTqHuar3t/xdCbKFZjyXFZFNsXVvgJu34CNLrHHTGJj9jiUfFnxWQYMo9UNUd4
a3PPG1HnbG7LAjlvj5JlJ5aqO5gshdnqb9uIQeR2CdzcCJgklwRGCyDT1pm7eoiv
WV19YBd81vKulLzgPavu3kRRe83yl29It2hwQ9FMs5w6ZV/X6ciTKo3etkX9nBD9
ZzJPsGQsBUy7CzO1jK4W01+u3ItmQS+1s4xtcFxdFY8o/q1zoqBlxpe5MQIWN6Qa
lryiET74gMHE/S5WrPlsq/gehxsdgc6GDUXG4dk8vn6OUMa6wb5wRO3VXGEc67IY
m4mDFTYiPvLaFOxtndlUWuCruKcCAwEAAaOBpzCBpDAMBgNVHRMEBTADAQH/MB0G
A1UdDgQWBBSDkIaYhLVZTwyLNTetNB2qV0gkVDBoBgNVHSMEYTBfgBSDkIaYhLVZ
TwyLNTetNB2qV0gkVKFEpEIwQDELMAkGA1UEBhMCQ0gxFTATBgNVBAoTDFByb3Rv
blZQTiBBRzEaMBgGA1UEAxMRUHJvdG9uVlBOIFJvb3QgQ0GCAQEwCwYDVR0PBAQD
AgEGMA0GCSqGSIb3DQEBDQUAA4ICAQCYr7LpvnfZXBCxVIVc2ea1fjxQ6vkTj0zM
htFs3qfeXpMRf+g1NAh4vv1UIwLsczilMt87SjpJ25pZPyS3O+/VlI9ceZMvtGXd
MGfXhTDp//zRoL1cbzSHee9tQlmEm1tKFxB0wfWd/inGRjZxpJCTQh8oc7CTziHZ
ufS+Jkfpc4Rasr31fl7mHhJahF1j/ka/OOWmFbiHBNjzmNWPQInJm+0ygFqij5qs
51OEvubR8yh5Mdq4TNuWhFuTxpqoJ87VKaSOx/Aefca44Etwcj4gHb7LThidw/ky
zysZiWjyrbfX/31RX7QanKiMk2RDtgZaWi/lMfsl5O+6E2lJ1vo4xv9pW8225B5X
eAeXHCfjV/vrrCFqeCprNF6a3Tn/LX6VNy3jbeC+167QagBOaoDA01XPOx7Odhsb
Gd7cJ5VkgyycZgLnT9zrChgwjx59JQosFEG1DsaAgHfpEl/N3YPJh68N7fwN41Cj
zsk39v6iZdfuet/sP7oiP5/gLmA/CIPNhdIYxaojbLjFPkftVjVPn49RqwqzJJPR
N8BOyb94yhQ7KO4F3IcLT/y/dsWitY0ZH4lCnAVV/v2YjWAWS3OWyC8BFx/Jmc3W
DK/yPwECUcPgHIeXiRjHnJt0Zcm23O2Q3RphpU+1SO3XixsXpOVOYP6rJIXW9bMZ
A1gTTlpi7A==
-----END CERTIFICATE-----`

	// protonVPNRootCA2019 is Proton's current Local Agent root CA
	// (O=Proton Technologies AG), valid 2019-10-17 to 2039-10-12, SHA-256
	// 47:47:92:C8:6C:A0:E7:2F:... Fetched from ProtonVPN/local-agent-rs and
	// cross-confirmed byte-identical with ProtonVPN/android-app (the go-vpn-lib
	// analog); decoded and chain-verified against protonVPNIntermediateCA1.
	protonVPNRootCA2019 = `-----BEGIN CERTIFICATE-----
MIIFnTCCA4WgAwIBAgIUCI574SM3Lyh47GyNl0WAOYrqb5QwDQYJKoZIhvcNAQEL
BQAwXjELMAkGA1UEBhMCQ0gxHzAdBgNVBAoMFlByb3RvbiBUZWNobm9sb2dpZXMg
QUcxEjAQBgNVBAsMCVByb3RvblZQTjEaMBgGA1UEAwwRUHJvdG9uVlBOIFJvb3Qg
Q0EwHhcNMTkxMDE3MDgwNjQxWhcNMzkxMDEyMDgwNjQxWjBeMQswCQYDVQQGEwJD
SDEfMB0GA1UECgwWUHJvdG9uIFRlY2hub2xvZ2llcyBBRzESMBAGA1UECwwJUHJv
dG9uVlBOMRowGAYDVQQDDBFQcm90b25WUE4gUm9vdCBDQTCCAiIwDQYJKoZIhvcN
AQEBBQADggIPADCCAgoCggIBAMkUT7zMUS5C+NjQ7YoGpVFlfbN9HFgG4JiKfHB8
QxnPPRgyTi0zVOAj1ImsRilauY8Ddm5dQtd8qcApoz6oCx5cFiiSQG2uyhS/59Zl
5wqIkw1o+CgwZgeWkq04lcrxhhfPgJZRFjrYVezy/Z2Ssd18s3/FFNQ+2iV1KC2K
z8eSPr50u+l9vEKsKiNGkJTdlWjoDKZM2C15i/h8Smi+PdJlx7WMTtYoVC1Fzq0r
aCPDQl18kspu11b6d8ECPWghKcDIIKuA0r0nGqF1GvH1AmbC/xUaNrKgz9AfioZL
MP/l22tVG3KKM1ku0eYHX7NzNHgkM2JKnBBannImQQBGTAcvvUlnfF3AHx4vzx7H
ahpBz8ebThx2uv+vzu8lCVEcKjQObGwLbAONJN2enug8hwSSZQv7tz7onDQWlYh0
El5fnkrEQGbukNnSyOqTwfobvBllIPzBqdO38eZFA0YTlH9plYjIjPjGl931lFAA
3G9t0x7nxAauLXN5QVp1yoF1tzXc5kN0SFAasM9VtVEOSMaGHLKhF+IMyVX8h5Iu
IRC8u5O672r7cHS+Dtx87LjxypqNhmbf1TWyLJSoh0qYhMr+BbO7+N6zKRIZPI5b
MXc8Be2pQwbSA4ZrDvSjFC9yDXmSuZTyVo6Bqi/KCUZeaXKof68oNxVYeGowNeQd
g/znAgMBAAGjUzBRMB0GA1UdDgQWBBR44WtTuEKCaPPUltYEHZoyhJo+4TAfBgNV
HSMEGDAWgBR44WtTuEKCaPPUltYEHZoyhJo+4TAPBgNVHRMBAf8EBTADAQH/MA0G
CSqGSIb3DQEBCwUAA4ICAQBBmzCQlHxOJ6izys3TVpaze+rUkA9GejgsB2DZXIcm
4Lj/SNzQsPlZRu4S0IZV253dbE1DoWlHanw5lnXwx8iU82X7jdm/5uZOwj2NqSqT
bTn0WLAC6khEKKe5bPTf18UOcwN82Le3AnkwcNAaBO5/TzFQVgnVedXr2g6rmpp9
gdedeEl9acB7xqfYfkrmijqYMm+xeG2rXaanch3HjweMDuZdT/Ub5G6oir0Kowft
lA1ytjXRg+X+yWymTpF/zGLYfSodWWjMKhpzZtRJZ+9B0pWXUyY7SuCj5T5SMIAu
x3NQQ46wSbHRolIlwh7zD7kBgkyLe7ByLvGFKa2Vw4PuWjqYwrRbFjb2+EKAwPu6
VTWz/QQTU8oJewGFipw94Bi61zuaPvF1qZCHgYhVojRy6KcqncX2Hx9hjfVxspBZ
DrVH6uofCmd99GmVu+qizybWQTrPaubfc/a2jJIbXc2bRQjYj/qmjE3hTlmO3k7V
EP6i8CLhEl+dX75aZw9StkqjdpIApYwX6XNDqVuGzfeTXXclk4N4aDPwPFM/Yo/e
KnvlNlKbljWdMYkfx8r37aOHpchH34cv0Jb5Im+1H07ywnshXNfUhRazOpubJRHn
bjDuBwWS1/Vwp5AJ+QHsPXhJdl3qHc1szJZVJb3VyAWvG/bWApKfFuZX18tiI4N0
EA==
-----END CERTIFICATE-----`

	// protonVPNIntermediateCA1 is Proton's current Local Agent intermediate CA,
	// issued by protonVPNRootCA2019, valid 2022-01-14 to 2032-01-12, SHA-256
	// A3:70:5C:D0:79:0C:8A:66:... Included alongside the 2019 root so trust
	// succeeds whether a server presents the full chain or just the leaf.
	// Same provenance as protonVPNRootCA2019.
	protonVPNIntermediateCA1 = `-----BEGIN CERTIFICATE-----
MIIFjDCCA3SgAwIBAgIBBDANBgkqhkiG9w0BAQsFADBeMQswCQYDVQQGEwJDSDEf
MB0GA1UECgwWUHJvdG9uIFRlY2hub2xvZ2llcyBBRzESMBAGA1UECwwJUHJvdG9u
VlBOMRowGAYDVQQDDBFQcm90b25WUE4gUm9vdCBDQTAeFw0yMjAxMTQxNjQ4MTBa
Fw0zMjAxMTIxNjQ4NDBaMEoxCzAJBgNVBAYTAkNIMRUwEwYDVQQKEwxQcm90b25W
UE4gQUcxJDAiBgNVBAMTG1Byb3RvblZQTiBJbnRlcm1lZGlhdGUgQ0EgMTCCAiIw
DQYJKoZIhvcNAQEBBQADggIPADCCAgoCggIBANv3uwQMFjYOx74taxadhczLbjCT
uT73jMz09EqFNv7O7UesXfYJ6kQgYV9YyE86znP4xbsswNUZYh+XdZUpOoP6Zu3t
R/iiYiuzi6jVYrJ66G89nPqS2mm5dn8Fbb8CRWkJygm8AdlYkDwYNldhDUrERlQd
CRDGsYYg/98dded+5pXnSG8Y/+iuLM6/YYhkUVQeCfq1L6XguSwu8CuvJjIjjE1P
ptUHa3Hc3tGziVydltKynxWlqb1dJqinGKiBZvYnoiV4motpFYwhc3Wd09JLPzeo
bhD2IAZ2evSatikMWDingEv1EJXpI+V/E2AK3xHKSkhw+YZx99tNxCiOu3U5BFAr
eZR3j2YnZzX1nEv9p02IGaWzzYJPNED0zSO2w07uthSmKcxA39VTvs91lptbcV7V
TxoJY0SErHIeVS3Scrnr7WvoOTuu3M3SCRqe6oI9oJZMOdfNsceBdvG+qlpOFICo
BjO53W4BK8KahzTd/PWlBRiVJ3UVv8xXwUDA+o9834DXVAobaAHXQtM9jNobqT98
FXhZktjOQEA2UORL581ZPxfKeHLRcgWJ5dmPsDBGy/L6/qW/yrm6DUDAdN5+q41+
gSNEjNBjLBJQFUmDk3l6Qxiu0uEDQ98oFvGHk5US2Kbj0OAq1RpiDjHci/536yua
9rTC+cxekTM2asdXAgMBAAGjaTBnMA4GA1UdDwEB/wQEAwIBBjASBgNVHRMBAf8E
CDAGAQH/AgEAMB8GA1UdIwQYMBaAFHjha1O4QoJo89SW1gQdmjKEmj7hMCAGA1Ud
JQEB/wQWMBQGCCsGAQUFBwMCBggrBgEFBQcDATANBgkqhkiG9w0BAQsFAAOCAgEA
fFMtLGksBmCWBbLu5SJW+6/8EtOoGD+QbCRc7kCpsKZOqgwKuVeEQHsTCJgeSyWM
XXnD5mqtEKcgaJ8bjgE2YkPPajiqnqAYPxJ4xCUXELY+Tm6LMifAuxtGIC9M04Cy
IIe44OtblEQDP+JB++TLKbwnj/+TAC7537eGxZa3Jesc4YUD2qUTp2Zqqo2Tzqib
iyuGCeVfc+OiG0xcZls9lvYOIAcEIqxvWEwgSCJUul1567b3/mKe5S2SkpY6du29
I3k3qhvSvrA1WtBlqAAeggLiQ5DE47LIMdJU+roYmk4TAJmibI2nKoonf1+OBF/S
Zg04xEd18dtAoX1CjgTHlIeNQzeGV6O0/jhn3BfNWB2a2A8u5mVxDyOG3ZJEjdKC
eiv6r/iEGI7BwOe3WSdvcmNpsa+UehbupN9azRyhEykXmG+LGF5DEylLxK128tdD
0rl3p1qEWcRYIdzE8iS7rp0y0wD0pz0ye80OyGXJYc3Y8WSxPVQL/t35x7gaKnIW
8S0Goqe7Or/F3bxYXh+kk1ARZyF0bmH/yOlkstV7ETsL7OB8aDEvlc/BG80bU68m
cQDquPP1RszuksYu6pGZPtwra23Wuo8alsxVg4aJhhIKP/iocJdWKnodMMAIF23N
+WPATcqIu3YrtUFWnNHGAa/z3xBx3VwPMGIOcmfVl4E=
-----END CERTIFICATE-----`

	// ProtonVPNRootCA is the PEM trust bundle passed to the Local Agent as
	// serverCAsPEM. It is the union of Proton's legacy (2017) and current
	// (2019 root + 2022 intermediate) PKIs, so a server chain anchored at
	// either validates. go-vpn-lib builds the pool with AppendCertsFromPEM,
	// which accepts the concatenation and skips any non-PEM line.
	ProtonVPNRootCA = protonVPNRootCALegacy + "\n" +
		protonVPNRootCA2019 + "\n" +
		protonVPNIntermediateCA1 + "\n"
)

// LocalAgent wraps the go-vpn-lib localAgent.AgentConnection.
type LocalAgent struct {
	mu   sync.RWMutex
	conn *localAgent.AgentConnection

	// State tracking
	state   string
	status  *localAgent.StatusMessage
	lastErr error

	// Channels for synchronization
	connectedCh chan struct{} // closed when agent reaches "Connected" state
	errorCh     chan error    // receives terminal errors

	// Callbacks
	onLog func(string)
}

// NewLocalAgent creates a new Local Agent connection.
// It connects to the Local Agent server via mTLS using the VPN certificate.
func NewLocalAgent(kp *api.KeyPair, cert *api.CertificateResponse, serverDomain string, features *localAgent.Features) (*LocalAgent, error) {
	la := &LocalAgent{
		connectedCh: make(chan struct{}),
		errorCh:     make(chan error, 1),
	}

	clientCertPEM := cert.Certificate
	clientKeyPEM := kp.Ed25519.PrivateKeyPKIXPem()

	conn, err := localAgent.NewAgentConnection(
		clientCertPEM,
		clientKeyPEM,
		ProtonVPNRootCA,
		LocalAgentHost,
		serverDomain,
		la, // implements NativeClient
		features,
		true, // connectivity available
		0,    // default keepalive
		0,    // default keepalive max count
	)
	if err != nil {
		return nil, fmt.Errorf("create local agent connection: %w", err)
	}
	la.conn = conn

	return la, nil
}

// WaitConnected blocks until the Local Agent reaches "Connected" state or times out.
func (la *LocalAgent) WaitConnected(timeout time.Duration) error {
	select {
	case <-la.connectedCh:
		return nil
	case err := <-la.errorCh:
		return fmt.Errorf("local agent error: %w", err)
	case <-time.After(timeout):
		la.mu.RLock()
		state := la.state
		la.mu.RUnlock()
		return fmt.Errorf("local agent timeout waiting for Connected (current state: %s)", state)
	}
}

// localAgentCloseTimeout bounds LocalAgent.Close. go-vpn-lib's
// AgentConnection.Close can block indefinitely when the tunnel is already
// wedged (it TLS-closes to the Local Agent at 10.2.0.1 over that very tunnel,
// with no deadline). teardown() closes the Local Agent BEFORE it flushes the
// kill switch, so a hung close strands the host network behind the kill switch
// until a reboot. Bounding the close lets teardown proceed to the flush.
const localAgentCloseTimeout = 2 * time.Second

// Close shuts down the Local Agent connection. It never blocks the caller for
// longer than localAgentCloseTimeout: a close that does not return in time is
// abandoned (the connection dies with the tunnel moments later anyway), so a
// hung close can no longer deadlock teardown before the kill switch is cleared.
func (la *LocalAgent) Close() {
	la.mu.RLock()
	conn := la.conn
	la.mu.RUnlock()
	if conn == nil {
		return
	}
	closeWithTimeout(func() { conn.Close() }, localAgentCloseTimeout)
}

// closeWithTimeout runs fn in a goroutine and waits up to d for it to return.
// It reports true if fn finished in time, false if it timed out; a timed-out fn
// is left running (abandoned) and the caller proceeds without it. Split out so
// the timeout behaviour is unit-tested without a live Local Agent connection.
func closeWithTimeout(fn func(), d time.Duration) bool {
	done := make(chan struct{})
	go func() {
		fn()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

// Status returns the last received status message.
func (la *LocalAgent) Status() *localAgent.StatusMessage {
	la.mu.RLock()
	defer la.mu.RUnlock()
	return la.status
}

// SetFeatures updates the requested features on the connection.
func (la *LocalAgent) SetFeatures(features *localAgent.Features) {
	if la.conn != nil {
		la.conn.SetFeatures(features)
	}
}

// NativeClient interface implementation

func (la *LocalAgent) Log(text string) {
	if la.onLog != nil {
		la.onLog(text)
	}
}

func (la *LocalAgent) OnState(state string) {
	la.mu.Lock()
	la.state = state
	la.mu.Unlock()

	consts := localAgent.Constants()
	switch state {
	case consts.StateConnected:
		select {
		case <-la.connectedCh:
			// already closed
		default:
			close(la.connectedCh)
		}
	case consts.StateClientCertificateExpiredError,
		consts.StateClientCertificateUnknownCA,
		consts.StateServerCertificateError:
		select {
		case la.errorCh <- fmt.Errorf("local agent terminal state: %s", state):
		default:
		}
	}
}

func (la *LocalAgent) OnError(code int, description string) {
	la.mu.Lock()
	la.lastErr = fmt.Errorf("local agent error %d: %s", code, description)
	la.mu.Unlock()
}

func (la *LocalAgent) OnStatusUpdate(status *localAgent.StatusMessage) {
	la.mu.Lock()
	la.status = status
	la.mu.Unlock()
}

func (la *LocalAgent) OnTlsSessionStarted() {}
func (la *LocalAgent) OnTlsSessionEnded()   {}

// DefaultFeatures returns the default Local Agent features for a VPN connection.
// For Secure Core servers, the "bouncing" feature is set to the entry country code.
func DefaultFeatures(cfg *api.CertificateFeatures, server *api.LogicalServer) *localAgent.Features {
	f := localAgent.NewFeatures()
	f.SetInt("netshield-level", int64(cfg.NetShieldLevel))
	f.SetBool("split-tcp", cfg.SplitTCP)
	f.SetBool("randomized-nat", cfg.RandomNAT)
	f.SetBool("port-forwarding", cfg.PortForwarding)
	if server != nil && server.IsSecureCore() {
		f.SetString("bouncing", server.EntryCountry)
	} else {
		f.SetString("bouncing", "0")
	}
	f.SetBool("jail", false)
	return f
}
