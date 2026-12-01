package sub

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/fatedier/frp/client"
	"github.com/fatedier/frp/client/proxy"
	"github.com/fatedier/frp/pkg/config"
	"github.com/fatedier/frp/pkg/config/source"
	v1 "github.com/fatedier/frp/pkg/config/v1"
	"github.com/fatedier/frp/pkg/policy/security"
)

var knockSSHUser = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

type approvedSSH struct {
	ID              string     `json:"id"`
	State           string     `json:"state"`
	PublicKey       string     `json:"ssh_public_key"`
	ExpiresAt       time.Time  `json:"expires_at"`
	Initiator       string     `json:"initiator"`
	DurationMinutes int        `json:"duration_minutes"`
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
			return serveKnockSSH(ctx, args[0])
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
	return approvedSSH{}, errors.New("support session is no longer available")
}

func serveKnockSSH(parent context.Context, id string) error {
	target, err := netip.ParseAddrPort(os.Getenv("KNOCK_SSH_TARGET"))
	if err != nil || !target.Addr().Is4() || !target.Addr().IsLoopback() || target.Port() == 0 {
		return errors.New("KNOCK_SSH_TARGET must be a dedicated loopback SSH listener")
	}
	webAddress := os.Getenv("KNOCK_WEB_TARGET")
	if webAddress == "" {
		webAddress = "127.0.0.1:1180"
	}
	webTarget, err := netip.ParseAddrPort(webAddress)
	if err != nil || webTarget.Port() != 1180 {
		return errors.New("KNOCK_WEB_TARGET must be a VOS IP address on port 1180")
	}
	user, keyFile := os.Getenv("KNOCK_SSH_USER"), os.Getenv("KNOCK_SSH_KEY_FILE")
	if !knockSSHUser.MatchString(user) || user == "root" ||
		!filepath.IsAbs(keyFile) || filepath.Base(keyFile) != "knock_authorized_keys" {
		return errors.New("configure a dedicated non-root user and an absolute knock_authorized_keys file")
	}
	relayFile, custom, err := knockRelayFile()
	if err != nil {
		return err
	}
	cfg, err := config.LoadClientConfigResult(relayFile, strictConfigMode)
	if err != nil {
		return err
	}
	// Build a detached client that owns only this session's single proxy.
	cfg.Common.WebServer.Port = 0
	cfg.Common.MetricsServer.Port = 0
	cfg.Common.Start = nil
	cfg.Common.Store = v1.StoreConfig{}
	cfg.Common.VirtualNet = v1.VirtualNetConfig{}
	host := ""
	if custom {
		host = cfg.Common.ServerAddr
	}
	name := "knock-" + id
	cfg.Common.ClientID = name
	bridgeCtx, closeBridge := context.WithCancel(parent)
	defer closeBridge()
	digest := sha256.Sum256([]byte(id))
	sourceIP := net.IPv4(127, digest[0], digest[1], digest[2])
	if sourceIP.Equal(net.IPv4(127, 0, 0, 1)) || sourceIP.Equal(net.IPv4(127, 0, 0, 0)) {
		sourceIP = net.IPv4(127, 1, 0, 1)
	}
	bridge, err := openKnockSSHBridge(bridgeCtx, target, sourceIP)
	if err != nil {
		return err
	}
	sshTarget := bridge.Addr().(*net.TCPAddr).AddrPort()
	proxies := []v1.ProxyConfigurer{knockTCPProxy(name, sshTarget), knockTCPProxy(name+"-web", webTarget)}
	configSource := source.NewConfigSource()
	if err := configSource.ReplaceAll(proxies, nil); err != nil {
		return err
	}
	service, err := client.NewService(client.ServiceOptions{
		Common:                 cfg.Common,
		ConfigSourceAggregator: source.NewAggregator(configSource),
		UnsafeFeatures:         security.NewUnsafeFeatures(nil),
	})
	if err != nil {
		return err
	}

	session, err := readSSHSession(parent, id)
	if err != nil {
		return err
	}
	if session.State != "approved" || !time.Now().Before(session.ExpiresAt) ||
		session.ExpiresAt.After(time.Now().Add(121*time.Minute)) {
		return errors.New("an active, approved SSH session is required")
	}
	keyExpiry := session.ExpiresAt
	if session.Initiator == "developer" && session.AccessStartedAt == nil {
		if session.DurationMinutes < 1 || session.DurationMinutes > 120 {
			return errors.New("invalid approved SSH duration")
		}
		keyExpiry = time.Now().Add(time.Duration(session.DurationMinutes) * time.Minute)
	}
	removeKey, err := installKnockKey(keyFile, id, session.PublicKey, keyExpiry, sourceIP)
	if err != nil {
		return err
	}
	if session.Initiator != "" && session.AccessStartedAt == nil {
		var response bytes.Buffer
		if err := knockRequest(parent, "POST", sessionsPath+"/"+id+"/key-installed", nil, &response); err != nil {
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
	err = monitorKnockSSH(ctx, service, done, session, name, user, target, webTarget, host)
	cancel()
	closeBridge()
	<-done
	// Report a terminal session after withdrawing this process's key and tunnel.
	err = errors.Join(err, removeKey())
	report, stop := context.WithTimeout(context.WithoutCancel(parent), 3*time.Second)
	defer stop()
	_ = knockRequest(report, "POST", sessionsPath+"/"+id+"/end", nil, io.Discard)
	if ctxErr := parent.Err(); err == nil && relayError != nil && ctxErr == nil && !errors.Is(relayError, context.DeadlineExceeded) && !errors.Is(relayError, context.Canceled) {
		return relayError
	}
	return err
}

func monitorKnockSSH(ctx context.Context, service *client.Service, done <-chan struct{}, session approvedSSH, name string, user string, target, webTarget netip.AddrPort, host string) error {
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	started := time.Now()
	ready := false
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-done:
			return nil
		case <-poll.C:
			current, err := readSSHSession(ctx, session.ID)
			if err == nil && (current.State == "approved" || current.State == "ready") {
				port := knockProxyPort(service, name)
				webPort := knockProxyPort(service, name+"-web")
				running := port != 0 && webPort != 0
				if running && !ready {
					for _, address := range []netip.AddrPort{target, webTarget} {
						conn, dialErr := net.DialTimeout("tcp", address.String(), time.Second)
						if dialErr != nil {
							err = dialErr
							break
						}
						conn.Close()
					}
				}
				if err == nil && running {
					endpoint := map[string]any{"port": port, "user": user, "web_port": webPort}
					if host != "" {
						endpoint["host"] = host
					}
					body, _ := json.Marshal(endpoint)
					err = knockRequest(ctx, "POST", sessionsPath+"/"+session.ID+"/ssh-ready", bytes.NewReader(body), io.Discard)
					ready = err == nil
				}
				if err == nil && (running || (!ready && time.Since(started) < 20*time.Second)) {
					continue
				}
				if err == nil {
					err = errors.New("SSH proxy is not running")
				}
			}
			if err == nil {
				return nil
			}
			return err
		}
	}
}

func knockWatchSSHCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "watch-ssh",
		Short: "Activate approved SSH sessions on this device",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			poll := time.NewTicker(time.Second)
			defer poll.Stop()
			attempted := make(map[string]bool)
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
					for _, session := range sessions {
						if session.State != "approved" || session.PublicKey == "" ||
							!knockSessionID.MatchString(session.ID) || attempted[session.ID] {
							continue
						}
						attempted[session.ID] = true
						runners.Go(func() {
							if err := serveKnockSSH(ctx, session.ID); err != nil {
								fmt.Fprintln(cmd.ErrOrStderr(), "Knock SSH activation failed")
								_ = knockRequest(ctx, "POST", sessionsPath+"/"+session.ID+"/end", nil, io.Discard)
							}
						})
					}
				}
			}
		},
	}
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
