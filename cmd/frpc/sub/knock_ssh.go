package sub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/fatedier/frp/client"
	"github.com/fatedier/frp/client/proxy"
	"github.com/fatedier/frp/pkg/config/source"
	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/pkg/policy/security"
)

var knockSSHUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

const (
	knockSSHReadyWait = 20 * time.Second
	// The current Knock server retires a ready session after 10 seconds
	// without a heartbeat. Keep the client budget below that deadline.
	knockSSHHeartbeatGrace = 8 * time.Second
	knockSSHProbeTimeout   = 2 * time.Second
)

var errKnockSessionUnavailable = errors.New("support session is no longer available")
var errKnockRelayUnavailable = errors.New("SSH proxy is not running")

func knockSupportDiagnostic(err error) string {
	var status knockStatusError
	var netErr net.Error
	var pathErr *os.PathError
	var execErr *exec.Error
	switch {
	case errors.Is(err, errKnockSessionUnavailable):
		return "authorization_unavailable"
	case errors.Is(err, errKnockRelayUnavailable):
		return "relay_unavailable"
	case errors.As(err, &status):
		return fmt.Sprintf("http_%d", status)
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "local_shutdown"
	case errors.As(err, &pathErr), errors.As(err, &execErr):
		// A path or exec failure is local. Both satisfy net.Error, so they
		// must be classified before the network branch.
		return "local_error"
	case errors.As(err, &netErr):
		if netErr.Timeout() {
			return "timeout"
		}
		return "network_error"
	default:
		return "local_error"
	}
}

type approvedSSH struct {
	ID              string     `json:"id"`
	State           string     `json:"state"`
	PublicKey       string     `json:"ssh_public_key"`
	ExpiresAt       time.Time  `json:"expires_at"`
	Initiator       string     `json:"initiator"`
	DurationMinutes int        `json:"duration_minutes"`
	RelayPort       int        `json:"relay_port"`
	ResumeSupported bool       `json:"resume_supported"`
	AccessStartedAt *time.Time `json:"access_started_at"`
}

func knockSSHCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "serve-ssh SESSION_ID",
		Short: "Run a temporary SSH tunnel for an approved session",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			if !knockSessionID.MatchString(args[0]) {
				return errors.New("invalid session ID")
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			mode, err := knockManagedSupportMode()
			if err != nil {
				return err
			}
			return serveKnockSSH(ctx, args[0], mode)
		},
	}
}

func readSSHSession(ctx context.Context, id string) (approvedSSH, error) {
	var response bytes.Buffer
	if err := knockRequest(ctx, "GET", sessionsPath, nil, &response); err != nil {
		return approvedSSH{}, err
	}
	var sessions []approvedSSH
	if err := json.Unmarshal(response.Bytes(), &sessions); err != nil {
		return approvedSSH{}, err
	}
	for _, session := range sessions {
		if session.ID == id {
			return session, nil
		}
	}
	return approvedSSH{}, errKnockSessionUnavailable
}

// knockSupportMode selects how the device reaches the host. The managed
// mode uses the dedicated key-only listener that the host installer created.
// The fallback mode uses the host's own SSH service with a built-in account
// and exists on devices where the installer never ran.
type knockSupportMode struct {
	fallback  bool
	sshTarget netip.AddrPort
	webTarget netip.AddrPort
	account   string
	// password belongs to the built-in account. The fallback path uses it to
	// install the session key on the host, so the developer never needs it.
	password string
}

// knockManagedSupportMode reads the endpoints that the host installer
// prepared for the dedicated support listener.
func knockManagedSupportMode() (knockSupportMode, error) {
	target, err := netip.ParseAddrPort(os.Getenv("KNOCK_SSH_TARGET"))
	if err != nil || !target.Addr().Is4() || !target.Addr().IsLoopback() || target.Port() == 0 {
		return knockSupportMode{}, errors.New("KNOCK_SSH_TARGET must be a dedicated loopback SSH listener")
	}
	webAddress := os.Getenv("KNOCK_WEB_TARGET")
	if webAddress == "" {
		webAddress = "127.0.0.1:1180"
	}
	webTarget, err := netip.ParseAddrPort(webAddress)
	if err != nil || webTarget.Port() != 1180 {
		return knockSupportMode{}, errors.New("KNOCK_WEB_TARGET must be a VOS IP address on port 1180")
	}
	return knockSupportMode{sshTarget: target, webTarget: webTarget}, nil
}

func serveKnockSSH(parent context.Context, id string, mode knockSupportMode) error {
	target, webTarget := mode.sshTarget, mode.webTarget
	_, custom, err := knockRelayFile()
	if err != nil {
		return err
	}
	session, err := readSSHSession(parent, id)
	if err != nil {
		return err
	}
	now := time.Now()
	resumable := session.ResumeSupported && !custom
	// The control server issues a per-session relay credential whenever it can
	// resume a session. That credential replaces the sealed relay settings, which
	// an enrolled device no longer receives, so the session always reaches the
	// relay the server selected for it.
	sessionRelay := !custom && (os.Getenv("KNOCK_SESSION_RELAY") == "1" || resumable)
	var relay *v1.ClientCommonConfig
	if !sessionRelay {
		relay, _, err = loadKnockRelay()
		if err != nil {
			return err
		}
	}
	if (session.State != "approved" && !(resumable && (session.State == "ready" || session.State == "reconnecting"))) ||
		!now.Before(session.ExpiresAt) {
		return errors.New("an active, approved SSH session is required")
	}
	if session.DurationMinutes < 1 || int64(session.DurationMinutes) > math.MaxInt64/int64(time.Minute) {
		return errors.New("invalid approved SSH duration")
	}
	configuredEnd := now.Add(time.Duration(session.DurationMinutes) * time.Minute)
	if session.ExpiresAt.After(configuredEnd.Add(time.Minute)) {
		return errors.New("approved SSH expiry exceeds the authorized duration")
	}
	if session.RelayPort < 0 || session.RelayPort > 65535 {
		return errors.New("invalid support session relay port")
	}
	if session.RelayPort != 0 && !custom && !sessionRelay {
		relay.ServerPort = session.RelayPort
	}
	var credential struct {
		Token string `json:"token"`
		Host  string `json:"relay_host"`
	}
	if resumable {
		var response bytes.Buffer
		if err := knockRequest(parent, "POST", sessionsPath+"/"+id+"/resume", nil, &response); err != nil {
			return err
		}
		if json.Unmarshal(response.Bytes(), &credential) != nil || len(credential.Token) != 64 {
			return errors.New("invalid support relay credential")
		}
		keepTrying := false
		if sessionRelay {
			if !validRelayHost(credential.Host) || session.RelayPort == 0 {
				return errors.New("invalid support session relay address")
			}
			relay = &v1.ClientCommonConfig{
				ServerAddr: credential.Host, ServerPort: session.RelayPort,
				Transport: v1.ClientTransportConfig{WireProtocol: "v2"},
				Auth: v1.AuthClientConfig{Method: v1.AuthMethodToken, Token: credential.Token,
					AdditionalScopes: []v1.AuthScope{v1.AuthScopeHeartBeats, v1.AuthScopeNewWorkConns}},
				LoginFailExit: &keepTrying,
			}
			if err := relay.Complete(); err != nil {
				return err
			}
		} else {
			relay.LoginFailExit = &keepTrying
		}
	}
	if relay == nil {
		return errors.New("session relay authorization is unavailable")
	}
	// The detached FRP client keeps this session's chosen relay for every reconnect.
	relay.WebServer.Port = 0
	relay.MetricsServer.Port = 0
	relay.Start = nil
	relay.Store = v1.StoreConfig{}
	relay.VirtualNet = v1.VirtualNetConfig{}
	host := ""
	if custom {
		host = relay.ServerAddr
	}
	name, clientID := knockSessionNames(id, mode.fallback, sessionRelay)
	relay.ClientID = clientID
	bridgeCtx, closeBridge := context.WithCancel(parent)
	defer closeBridge()
	digest := sha256.Sum256([]byte(id))
	sourceIP := net.IPv4(127, digest[0], digest[1], digest[2])
	if sourceIP.Equal(net.IPv4(127, 0, 0, 1)) || sourceIP.Equal(net.IPv4(127, 0, 0, 0)) {
		sourceIP = net.IPv4(127, 1, 0, 1)
	}
	sshTarget := target
	if !mode.fallback {
		bridge, err := openKnockSSHBridge(bridgeCtx, target, sourceIP)
		if err != nil {
			return err
		}
		sshTarget = bridge.Addr().(*net.TCPAddr).AddrPort()
	}
	sshProxy := knockTCPProxy(name, sshTarget)
	webProxy := knockTCPProxy(name+"-web", webTarget)
	if credential.Token != "" {
		sshProxy.Metadatas = map[string]string{"knock_resume_token": credential.Token}
		webProxy.Metadatas = map[string]string{"knock_resume_token": credential.Token}
	}
	proxies := []v1.ProxyConfigurer{sshProxy, webProxy}
	configSource := source.NewConfigSource()
	if err := configSource.ReplaceAll(proxies, nil); err != nil {
		return err
	}
	service, err := client.NewService(client.ServiceOptions{
		Common:                 relay,
		ConfigSourceAggregator: source.NewAggregator(configSource),
		UnsafeFeatures:         security.NewUnsafeFeatures(nil),
	})
	if err != nil {
		return err
	}

	// Only the host agent owns the managed support account. The application
	// container cannot create it: it runs read-only and carries no useradd, so
	// the fallback path must not try to manage the host account.
	if !mode.fallback && os.Getenv(knockPreflightEnv) != "" {
		check, cancel := context.WithTimeout(parent, 4*time.Second)
		err := ensureKnockHostAccount(check)
		cancel()
		if err != nil {
			return err
		}
	}
	user := mode.account
	var users []string
	removeKey := func() error { return nil }
	// keyInstalled records whether the session key reached the host account.
	// The console tells the developer which credential the session accepts.
	keyInstalled := !mode.fallback
	keyExpiry := session.ExpiresAt
	if session.Initiator == "developer" && session.AccessStartedAt == nil {
		keyExpiry = configuredEnd
	}
	if !mode.fallback {
		accounts, managed, accountErr := knockAccounts(parent)
		if accountErr != nil {
			return accountErr
		}
		if managed {
			for _, account := range accounts {
				users = append(users, account.name)
			}
		}
		if len(accounts) != 0 {
			user = accounts[0].name
		}
		installed, installErr := installKnockAccountKeys(accounts, id, session.PublicKey, keyExpiry, sourceIP)
		if installErr != nil {
			return installErr
		}
		removeKey = installed
	} else if session.PublicKey != "" && mode.password != "" {
		// The fallback path has no host agent, so the container installs the
		// session key on the host with the built-in account password. The
		// developer logs in with the key they submitted and never receives the
		// account password.
		installed, installErr := knockFallbackInstallKey(parent, mode.sshTarget,
			knockFallbackAccount{name: mode.account, password: mode.password}, id, session.PublicKey, keyExpiry)
		if installErr != nil {
			slog.Warn("Knock session key installation failed", "source", "host_account",
				"session_id", id, "reason", installErr.Error())
			keyInstalled = false
		} else {
			removeKey = installed
			keyInstalled = true
		}
	}
	// The report names the credential the session accepts, so the console
	// can tell a public key login from the built-in account password. A
	// customer request already started its work timer when the developer
	// claimed it, so the session state decides the report.
	if session.Initiator != "" && session.State == "approved" {
		var response bytes.Buffer
		// The report tells the console whether the session key reached the
		// host, so it can show the credential the developer has to use.
		report, err := json.Marshal(map[string]bool{"installed": keyInstalled})
		if err != nil {
			_ = removeKey()
			return err
		}
		if err := knockRequest(parent, "POST", sessionsPath+"/"+id+"/key-installed", bytes.NewReader(report), &response); err != nil {
			_ = removeKey()
			return err
		}
		if err := json.Unmarshal(response.Bytes(), &session); err != nil {
			_ = removeKey()
			return err
		}
	}
	ctx, cancel := context.WithDeadline(parent, session.ExpiresAt)
	defer cancel()
	done := make(chan struct{})
	var relayError error
	go func() {
		defer close(done)
		relayError = service.Run(ctx)
	}()
	err = monitorKnockSSH(ctx, service, done, session, name, user, users, target, webTarget, host, resumable)
	cancel()
	closeBridge()
	<-done
	// Report a terminal session after withdrawing this process's key and tunnel.
	err = errors.Join(err, removeKey())
	if !resumable {
		report, stop := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
		defer stop()
		_ = knockRequest(report, "POST", sessionsPath+"/"+id+"/end", nil, io.Discard)
	}
	if ctxErr := parent.Err(); err == nil && relayError != nil && ctxErr == nil && !errors.Is(relayError, context.DeadlineExceeded) && !errors.Is(relayError, context.Canceled) {
		return relayError
	}
	return err
}

func monitorKnockSSH(ctx context.Context, service *client.Service, done <-chan struct{}, session approvedSSH, name string, user string, users []string, target, webTarget netip.AddrPort, host string, resumable bool) error {
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	started := time.Now()
	var lastHeartbeat time.Time
	interrupted := false
	for {
		select {
		case <-ctx.Done():
			logKnockContextStop(ctx, session.ID)
			return nil
		case <-done:
			slog.Info("Knock support relay worker stopped", "source", "host_agent", "session_id", session.ID)
			return nil
		case <-poll.C:
			deadline := time.Now().Add(knockSSHProbeTimeout)
			if !resumable && !lastHeartbeat.IsZero() {
				if cutoff := lastHeartbeat.Add(knockSSHHeartbeatGrace); cutoff.Before(deadline) {
					deadline = cutoff
				}
			}
			probe, cancel := context.WithDeadline(ctx, deadline)
			port := knockProxyPort(service, name)
			webPort := knockProxyPort(service, name+"-web")
			running := port != 0 && webPort != 0
			var err error
			if running {
				err = pulseKnockSSH(probe, session.ID, user, users, host, port, webPort, target, webTarget, lastHeartbeat.IsZero())
			} else {
				// Keep checking for cancellation while FRP is reconnecting.
				var current approvedSSH
				current, err = readSSHSession(probe, session.ID)
				if err == nil && current.State != "approved" && current.State != "ready" && current.State != "reconnecting" {
					err = errKnockSessionUnavailable
				}
			}
			cancel()
			if ctx.Err() != nil {
				logKnockContextStop(ctx, session.ID)
				return nil
			}
			if errors.Is(err, errKnockSessionUnavailable) {
				slog.Info("Knock support authority ended", "source", "host_agent", "session_id", session.ID)
				return nil
			}
			now := time.Now()
			if running && err == nil {
				if interrupted {
					slog.Info("Knock support restored", "source", "host_agent", "session_id", session.ID)
					interrupted = false
				}
				lastHeartbeat = now
				continue
			}
			if err == nil {
				err = errKnockRelayUnavailable
			}
			if canRetryKnockSSHUntil(now, started, lastHeartbeat, err, resumable) {
				if !lastHeartbeat.IsZero() && !interrupted {
					slog.Warn("Knock support interrupted", "source", "host_agent", "session_id", session.ID, "reason", knockSupportDiagnostic(err))
					interrupted = true
				}
				continue
			}
			return err
		}
	}
}

func logKnockContextStop(ctx context.Context, id string) {
	reason := "local_shutdown"
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		reason = "authorization_expired"
	}
	slog.Info("Knock support stopped", "source", "host_agent", "session_id", id, "reason", reason)
}

func pulseKnockSSH(ctx context.Context, id, user string, users []string, host string, port, webPort int, target, webTarget netip.AddrPort, first bool) error {
	if first {
		dialer := &net.Dialer{Timeout: time.Second}
		for _, address := range []netip.AddrPort{target, webTarget} {
			conn, err := dialer.DialContext(ctx, "tcp", address.String())
			if err != nil {
				return err
			}
			conn.Close()
		}
	}
	endpoint := map[string]any{"port": port, "user": user, "web_port": webPort}
	if len(users) != 0 {
		endpoint["users"] = users
	}
	if host != "" {
		endpoint["host"] = host
	}
	body, _ := json.Marshal(endpoint)
	// A successful heartbeat also confirms that the session is still authorized.
	return knockRequest(ctx, "POST", sessionsPath+"/"+id+"/ssh-ready", bytes.NewReader(body), io.Discard)
}

func canRetryKnockSSH(now, started, lastHeartbeat time.Time, err error) bool {
	return canRetryKnockSSHUntil(now, started, lastHeartbeat, err, false)
}

func canRetryKnockSSHUntil(now, started, lastHeartbeat time.Time, err error, resumable bool) bool {
	var rejected knockStatusError
	if errors.Is(err, errKnockSessionUnavailable) ||
		(errors.As(err, &rejected) && rejected != http.StatusRequestTimeout &&
			rejected != http.StatusTooManyRequests && rejected < 500) {
		return false
	}
	if resumable {
		return true
	}
	if lastHeartbeat.IsZero() {
		return now.Sub(started) < knockSSHReadyWait
	}
	return now.Sub(lastHeartbeat) < knockSSHHeartbeatGrace
}

func knockWatchSSHCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "watch-ssh",
		Short: "Activate approved SSH sessions on this device",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			mode, err := knockManagedSupportMode()
			if err != nil {
				return err
			}
			if path := os.Getenv(knockPreflightEnv); path != "" {
				closeSocket, err := listenKnockPreflight(ctx, path)
				if err != nil {
					return err
				}
				defer closeSocket()
			}
			poll := time.NewTicker(time.Second)
			defer poll.Stop()
			attempted := make(map[string]bool)
			var running sync.Map
			var runners sync.WaitGroup
			defer runners.Wait()
			for {
				select {
				case <-ctx.Done():
					return nil
				case <-poll.C:
					var response bytes.Buffer
					if err := knockRequest(ctx, "GET", sessionsPath, nil, &response); err != nil {
						continue
					}
					var sessions []approvedSSH
					if json.Unmarshal(response.Bytes(), &sessions) != nil || len(sessions) == 0 {
						continue
					}
					_, custom, relayErr := knockRelayFile()
					for _, session := range sessions {
						resumable := session.ResumeSupported && relayErr == nil && !custom
						if session.PublicKey == "" || !knockSessionID.MatchString(session.ID) ||
							(session.State != "approved" && !(resumable && (session.State == "ready" || session.State == "reconnecting"))) {
							continue
						}
						if !resumable && attempted[session.ID] {
							continue
						}
						if _, busy := running.LoadOrStore(session.ID, true); busy {
							continue
						}
						release, ok := lockKnockSession()
						if !ok {
							running.Delete(session.ID)
							continue
						}
						if !resumable {
							attempted[session.ID] = true
						}
						runners.Go(func() {
							defer running.Delete(session.ID)
							defer release()
							if err := serveKnockSSH(ctx, session.ID, mode); err != nil {
								slog.Warn("Knock support failed", "source", "host_agent", "session_id", session.ID, "reason", knockSupportDiagnostic(err))
								if !resumable {
									_ = knockRequest(ctx, "POST", sessionsPath+"/"+session.ID+"/end", nil, io.Discard)
								}
							}
						})
					}
				}
			}
		},
	}
}

// knockSessionNames returns the proxy name and the client identity for a
// support session. The relay reserves the plain session names for the leased
// support proxies, so a session without that lease must not claim one of them.
func knockSessionNames(id string, fallback, sessionRelay bool) (string, string) {
	name := "knock-" + id
	if fallback && !sessionRelay {
		name = "knock-fallback-" + id
	}
	clientID := name
	if sessionRelay {
		clientID = "knock-session-" + id
	}
	return name, clientID
}

func knockTCPProxy(name string, target netip.AddrPort) *v1.TCPProxyConfig {
	return &v1.TCPProxyConfig{ProxyBaseConfig: v1.ProxyBaseConfig{
		Name: name, Type: "tcp",
		ProxyBackend: v1.ProxyBackend{
			LocalIP: target.Addr().String(), LocalPort: int(target.Port()),
		},
	}}
}

func knockProxyPort(service *client.Service, name string) int {
	status, ok := service.StatusExporter().GetProxyStatus(name)
	if !ok || status.Phase != proxy.ProxyPhaseRunning {
		return 0
	}
	_, rawPort, err := net.SplitHostPort(status.RemoteAddr)
	if err != nil {
		return 0
	}
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 28000 || port > 38000 {
		return 0
	}
	return port
}
