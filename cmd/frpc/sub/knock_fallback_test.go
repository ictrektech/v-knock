package sub

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestKnockFallbackAccounts(t *testing.T) {
	accounts, err := knockFallbackAccounts("")
	if err != nil {
		t.Fatalf("the built-in accounts must be available: %v", err)
	}
	if len(accounts) != 2 || accounts[0].name != "ictrek" || accounts[1].name != "vivibit" {
		t.Fatalf("unexpected built-in accounts: %+v", accounts)
	}
	accounts, err = knockFallbackAccounts("operator:pw, second:other:pass")
	if err != nil {
		t.Fatalf("a custom account list must parse: %v", err)
	}
	if len(accounts) != 2 || accounts[0].name != "operator" || accounts[1].password != "other:pass" {
		t.Fatalf("unexpected custom accounts: %+v", accounts)
	}
	for _, invalid := range []string{"root:pw", "Bad Name:pw", "name:", "name"} {
		if _, err := knockFallbackAccounts(invalid); err == nil {
			t.Fatalf("account %q must be rejected", invalid)
		}
	}
}

func TestKnockFallbackTarget(t *testing.T) {
	t.Setenv(knockFallbackSSHTargetEnv, "")
	t.Setenv(knockFallbackHostAddressEnv, "172.18.0.1")
	target, err := knockFallbackTarget(knockFallbackSSHTargetEnv, "172.18.0.1", 22)
	if err != nil {
		t.Fatalf("the host address must provide the SSH endpoint: %v", err)
	}
	if target.String() != "172.18.0.1:22" {
		t.Fatalf("unexpected SSH endpoint: %s", target)
	}
	t.Setenv(knockFallbackSSHTargetEnv, "10.0.0.5:2222")
	target, err = knockFallbackTarget(knockFallbackSSHTargetEnv, "172.18.0.1", 22)
	if err != nil || target.String() != "10.0.0.5:2222" {
		t.Fatalf("the configured endpoint must win: %s %v", target, err)
	}
	t.Setenv(knockFallbackSSHTargetEnv, "not-an-endpoint")
	target, err = knockFallbackTarget(knockFallbackSSHTargetEnv, "172.18.0.1", 22)
	if err != nil || target.String() != "172.18.0.1:22" {
		t.Fatalf("an unusable endpoint must fall back to the host address: %s %v", target, err)
	}
	if _, err := knockFallbackTarget(knockFallbackSSHTargetEnv, "", 22); err == nil {
		t.Fatal("a missing host address must be reported")
	}
}

func TestKnockFallbackAccountSelection(t *testing.T) {
	config := knockFallbackConfig{
		sshTarget: netip.MustParseAddrPort("172.18.0.1:22"),
		accounts: []knockFallbackAccount{
			{name: "ictrek", password: "ictrek"},
			{name: "vivibit", password: "vivibit_inc"},
		},
	}
	account, err := knockFallbackAccountForLogin(t.Context(), config,
		func(_ context.Context, _ netip.AddrPort, account knockFallbackAccount) (bool, error) {
			return account.name == "vivibit", nil
		})
	if err != nil || account != "vivibit" {
		t.Fatalf("the accepted account must be reported: %s %v", account, err)
	}
	if _, err := knockFallbackAccountForLogin(t.Context(), config,
		func(context.Context, netip.AddrPort, knockFallbackAccount) (bool, error) {
			return false, nil
		}); err == nil {
		t.Fatal("a host that accepts no account must be reported")
	}
}

func TestKnockHostAgentActiveWithoutPreflight(t *testing.T) {
	if knockHostAgentActive(t.Context(), "") {
		t.Fatal("a device without a host agent must not report one")
	}
}

func TestKnockFallbackReportsHostAccount(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef"
	var body map[string]any
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != sessionsPath+"/"+id+"/ssh-ready" {
			t.Errorf("unexpected heartbeat: %s %s", r.Method, r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer controller.Close()
	t.Setenv("KNOCK_API_URL", controller.URL)
	t.Setenv("KNOCK_API_URL_FILE", "")
	t.Setenv("KNOCK_DEVICE_TOKEN", "fixture")
	t.Setenv("KNOCK_DEVICE_TOKEN_FILE", "")
	t.Setenv("KNOCK_API_CA_FILE", "")

	err := pulseKnockSSH(t.Context(), id, "ictrek", nil, "", 28001, 28002,
		netip.AddrPort{}, netip.AddrPort{}, false)
	if err != nil {
		t.Fatalf("the heartbeat must reach the control service: %v", err)
	}
	if body["user"] != "ictrek" {
		t.Fatalf("the host account must be reported: %v", body)
	}
	if _, ok := body["users"]; ok {
		t.Fatalf("the fallback must not report a managed account list: %v", body)
	}
}

// startKnockFallbackSSHServer runs an SSH server that accepts one password.
func startKnockFallbackSSHServer(t *testing.T, user, password string) netip.AddrPort {
	t.Helper()
	config := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
			if conn.User() == user && string(given) == password {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("password rejected")
		},
	}
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					_ = conn.Close()
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					_ = channel.Reject(ssh.Prohibited, "no channels")
				}
			}()
		}
	}()
	address, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return address
}

func TestKnockFallbackLoginAgainstSSHServer(t *testing.T) {
	target := startKnockFallbackSSHServer(t, "ictrek", "ictrek")
	accepted, err := knockFallbackLogin(t.Context(), target, knockFallbackAccount{name: "ictrek", password: "ictrek"})
	if err != nil || !accepted {
		t.Fatalf("the host must accept the matching password: %v %v", accepted, err)
	}
	accepted, err = knockFallbackLogin(t.Context(), target, knockFallbackAccount{name: "ictrek", password: "wrong"})
	if err != nil || accepted {
		t.Fatalf("the host must reject a wrong password: %v %v", accepted, err)
	}
}

// TestKnockFallbackAccountOnHost probes a real device. It runs only when
// KNOCK_FALLBACK_TEST_TARGET names a reachable SSH endpoint.
func TestKnockFallbackAccountOnHost(t *testing.T) {
	target := strings.TrimSpace(os.Getenv("KNOCK_FALLBACK_TEST_TARGET"))
	if target == "" {
		t.Skip("set KNOCK_FALLBACK_TEST_TARGET to probe a real host")
	}
	address, err := netip.ParseAddrPort(target)
	if err != nil {
		t.Fatalf("invalid test target: %v", err)
	}
	accounts, err := knockFallbackAccounts(os.Getenv("KNOCK_FALLBACK_TEST_ACCOUNTS"))
	if err != nil {
		t.Fatal(err)
	}
	account, err := knockFallbackAccountFor(t.Context(), knockFallbackConfig{sshTarget: address, accounts: accounts})
	if err != nil {
		t.Fatalf("the host must accept one built-in account: %v", err)
	}
	t.Logf("the host accepted the built-in account %q", account)
}
