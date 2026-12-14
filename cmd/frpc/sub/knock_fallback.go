package sub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/spf13/cobra"
)

// A VOS device normally runs the V-Knock host installer. That script creates
// the managed support account, a dedicated key-only SSH listener and the host
// agent that owns the relay tunnel. A device that never ran the installer has
// none of them, so the application container takes the session over: it keeps
// the relay tunnel itself and the developer logs in with a built-in host
// account. Nothing of the installer is assumed to exist in that mode.
const (
	knockFallbackSSHTargetEnv   = "KNOCK_FALLBACK_SSH_TARGET"
	knockFallbackWebTargetEnv   = "KNOCK_FALLBACK_WEB_TARGET"
	knockFallbackAccountsEnv    = "KNOCK_FALLBACK_ACCOUNTS"
	knockFallbackHostAddressEnv = "VOS_HOST_GW_IP"
)

// The built-in VOS host accounts and the passwords the system image gives
// them. A device that accepts password authentication can be reached with
// them without any host provisioning.
const knockFallbackDefaultAccounts = "ictrek:ictrek,vivibit:vivibit_inc"

type knockFallbackAccount struct {
	name     string
	password string
}

type knockFallbackConfig struct {
	sshTarget netip.AddrPort
	webTarget netip.AddrPort
	accounts  []knockFallbackAccount
}

// knockFallbackConfigFromEnv reads the fallback endpoints. The SSH endpoint is
// the host's own SSH service as seen from the application container, and the
// web endpoint is the VOS gateway that serves the device pages.
func knockFallbackConfigFromEnv() (knockFallbackConfig, error) {
	host := strings.TrimSpace(os.Getenv(knockFallbackHostAddressEnv))
	sshTarget, err := knockFallbackTarget(knockFallbackSSHTargetEnv, host, 22)
	if err != nil {
		return knockFallbackConfig{}, err
	}
	webTarget, err := knockFallbackTarget(knockFallbackWebTargetEnv, host, 1180)
	if err != nil {
		return knockFallbackConfig{}, err
	}
	accounts, err := knockFallbackAccounts(os.Getenv(knockFallbackAccountsEnv))
	if err != nil {
		return knockFallbackConfig{}, err
	}
	return knockFallbackConfig{sshTarget: sshTarget, webTarget: webTarget, accounts: accounts}, nil
}

func knockFallbackTarget(env, host string, port uint16) (netip.AddrPort, error) {
	value := strings.TrimSpace(os.Getenv(env))
	if target, err := netip.ParseAddrPort(value); err == nil && target.Port() != 0 {
		return target, nil
	}
	if host == "" {
		return netip.AddrPort{}, fmt.Errorf("%s is not configured", env)
	}
	target, err := netip.ParseAddrPort(net.JoinHostPort(host, strconv.Itoa(int(port))))
	if err != nil || target.Port() == 0 {
		return netip.AddrPort{}, fmt.Errorf("%s must be an IP address and a port", env)
	}
	return target, nil
}

func knockFallbackAccounts(value string) ([]knockFallbackAccount, error) {
	if strings.TrimSpace(value) == "" {
		value = knockFallbackDefaultAccounts
	}
	var accounts []knockFallbackAccount
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		name, password, ok := strings.Cut(entry, ":")
		name = strings.TrimSpace(name)
		if !ok || !knockSSHUser.MatchString(name) || name == "root" || password == "" {
			return nil, errors.New("each host account needs a user name and a password")
		}
		accounts = append(accounts, knockFallbackAccount{name: name, password: password})
	}
	if len(accounts) == 0 {
		return nil, errors.New("no host account is configured for the fallback")
	}
	return accounts, nil
}

// knockFallbackResolver finds the built-in account that the host accepts. The
// host owns its own accounts, so the device confirms them instead of trusting
// a fixed name.
type knockFallbackResolver struct {
	config  knockFallbackConfig
	mu      sync.Mutex
	account string
	checked time.Time

	recordMu   sync.Mutex
	recorded   knockFallbackRecord
	recordFile string
}

func newKnockFallbackResolver() (*knockFallbackResolver, error) {
	config, err := knockFallbackConfigFromEnv()
	if err != nil {
		return nil, err
	}
	resolver := &knockFallbackResolver{config: config, recordFile: knockFallbackAccountPath()}
	resolver.restore()
	return resolver, nil
}

// confirm returns the host account that accepts password authentication.
func (r *knockFallbackResolver) confirm(ctx context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.account != "" && time.Since(r.checked) < time.Minute {
		return r.account, nil
	}
	account, err := knockFallbackAccountFor(ctx, r.config)
	r.account, r.checked = account, time.Now()
	if err == nil && account != "" {
		r.recordAsync(knockFallbackModeHostAccount, account)
	}
	return account, err
}

// credential returns the built-in account credentials for a confirmed account.
func (r *knockFallbackResolver) credential(name string) (knockFallbackAccount, bool) {
	for _, account := range r.config.accounts {
		if account.name == name {
			return account, true
		}
	}
	return knockFallbackAccount{}, false
}

// known reports the confirmed account without contacting the host again.
func (r *knockFallbackResolver) known() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.account
}

func knockFallbackAccountFor(ctx context.Context, config knockFallbackConfig) (string, error) {
	return knockFallbackAccountForLogin(ctx, config, knockFallbackLogin)
}

// knockFallbackAccountForLogin picks the first account that the host accepts.
func knockFallbackAccountForLogin(ctx context.Context, config knockFallbackConfig,
	login func(context.Context, netip.AddrPort, knockFallbackAccount) (bool, error)) (string, error) {
	var failure error
	for _, account := range config.accounts {
		accepted, err := login(ctx, config.sshTarget, account)
		if err != nil {
			failure = err
			continue
		}
		if accepted {
			return account.name, nil
		}
	}
	if failure != nil {
		return "", failure
	}
	return "", errors.New("no built-in host account accepts password authentication")
}

// knockFallbackAuthMethods authenticates with the built-in account password.
func knockFallbackAuthMethods(account knockFallbackAccount) []ssh.AuthMethod {
	return []ssh.AuthMethod{
		ssh.Password(account.password),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range answers {
				answers[i] = account.password
			}
			return answers, nil
		}),
	}
}

// knockFallbackLogin reports whether the host accepts the account password.
func knockFallbackLogin(ctx context.Context, target netip.AddrPort, account knockFallbackAccount) (bool, error) {
	dialer := net.Dialer{Timeout: 4 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", target.String())
	if err != nil {
		return false, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	client, channels, requests, err := ssh.NewClientConn(conn, target.String(), &ssh.ClientConfig{
		User: account.name,
		Auth: knockFallbackAuthMethods(account),
		// The probe only confirms that a built-in account can authenticate on
		// this device. The support tunnel reaches the same host service, so the
		// probe does not need to verify its host key.
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		Timeout:         10 * time.Second,
	})
	if err != nil {
		return false, nil
	}
	_ = ssh.NewClient(client, channels, requests).Close()
	return true, nil
}

// knockProbeHostAccountCommand reports the built-in host account the device
// accepts. It answers the question an operator asks on a device without a
// host agent: which account reaches this host.
func knockProbeHostAccountCommand() *cobra.Command {
	return &cobra.Command{
		Use: "probe-host-account", Short: "Report the built-in host account this device accepts", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true
			resolver, err := newKnockFallbackResolver()
			if err != nil {
				return err
			}
			account, err := resolver.confirm(cmd.Context())
			if err != nil {
				return err
			}
			_, err = io.WriteString(cmd.OutOrStdout(), account+"\n")
			return err
		},
	}
}

// knockHostAgentActive reports whether the host agent still answers. The host
// agent owns every session while it runs, and the application container only
// takes over after it stops.
func knockHostAgentActive(ctx context.Context, path string) bool {
	if path == "" {
		return false
	}
	return verifyKnockHost(ctx, path)
}

// knockFallbackBroker activates approved sessions inside the application
// container while the host agent is not running.
func knockFallbackBroker(ctx context.Context, preflight string, resolver *knockFallbackResolver) {
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	var attempted, running sync.Map
	var runners sync.WaitGroup
	defer runners.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			var response bytes.Buffer
			if err := knockRequest(ctx, "GET", sessionsPath, nil, &response); err != nil {
				continue
			}
			var sessions []approvedSSH
			if json.Unmarshal(response.Bytes(), &sessions) != nil {
				continue
			}
			_, custom, relayErr := knockRelayFile()
			for _, session := range sessions {
				resumable := session.ResumeSupported && relayErr == nil && !custom
				if session.PublicKey == "" || !knockSessionID.MatchString(session.ID) ||
					(session.State != "approved" && !(resumable && (session.State == "ready" || session.State == "reconnecting"))) {
					continue
				}
				if !resumable {
					if _, tried := attempted.Load(session.ID); tried {
						continue
					}
				}
				if _, busy := running.LoadOrStore(session.ID, true); busy {
					continue
				}
				// The host agent owns the session while it answers. The check
				// runs only for a session that needs serving, because the host
				// preflight is a full check of the host environment.
				if knockHostAgentActive(ctx, preflight) {
					running.Delete(session.ID)
					continue
				}
				release, ok := lockKnockSession()
				if !ok {
					running.Delete(session.ID)
					continue
				}
				runners.Go(func() {
					defer running.Delete(session.ID)
					defer release()
					account, err := resolver.confirm(ctx)
					if err != nil {
						// The host account is not reachable yet. Leave the
						// session open and try again on a later tick.
						slog.Warn("Knock host account is unavailable", "source", "host_agent", "session_id", session.ID, "reason", err.Error())
						return
					}
					if !resumable {
						attempted.Store(session.ID, true)
					}
					credential, _ := resolver.credential(account)
					mode := knockSupportMode{
						fallback:  true,
						sshTarget: resolver.config.sshTarget,
						webTarget: resolver.config.webTarget,
						account:   account,
						password:  credential.password,
					}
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
}
