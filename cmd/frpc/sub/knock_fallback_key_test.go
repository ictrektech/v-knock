package sub

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

// startKnockFallbackKeyHost runs a host SSH service that accepts one
// password and executes the scripts the installer sends, so the test sees the
// same authorized_keys file the host would keep.
func startKnockFallbackKeyHost(t *testing.T, user, password, home string) netip.AddrPort {
	t.Helper()
	return startKnockFallbackKeyHostVersion(t, user, password, home, "")
}

// startKnockFallbackKeyHostVersion runs the same service, but reports a
// specific identification, so the test can cover the key formats the host
// service understands.
func startKnockFallbackKeyHostVersion(t *testing.T, user, password, home, version string) netip.AddrPort {
	t.Helper()
	config := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, given []byte) (*ssh.Permissions, error) {
			if conn.User() == user && string(given) == password {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("password rejected")
		},
	}
	if version != "" {
		config.ServerVersion = version
	}
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(hostKey)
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
			go serveKnockFallbackKeyHost(conn, config, home)
		}
	}()
	target, err := netip.ParseAddrPort(listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func serveKnockFallbackKeyHost(conn net.Conn, config *ssh.ServerConfig, home string) {
	serverConn, channels, requests, err := ssh.NewServerConn(conn, config)
	if err != nil {
		_ = conn.Close()
		return
	}
	defer serverConn.Close()
	go ssh.DiscardRequests(requests)
	for newChannel := range channels {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "unsupported")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			continue
		}
		go serveKnockFallbackKeySession(channel, requests, home)
	}
}

func serveKnockFallbackKeySession(channel ssh.Channel, requests <-chan *ssh.Request, home string) {
	defer channel.Close()
	for request := range requests {
		if request.Type != "exec" {
			if request.WantReply {
				_ = request.Reply(false, nil)
			}
			continue
		}
		// The client waits for the exec reply before it sends the script,
		// so the reply has to come first.
		if request.WantReply {
			_ = request.Reply(true, nil)
		}
		command := exec.Command("sh", "-s")
		command.Dir = home
		command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin"}
		command.Stdin = channel
		var output bytes.Buffer
		command.Stdout = &output
		command.Stderr = &output
		runErr := command.Run()
		_, _ = channel.Write(output.Bytes())
		status := uint32(0)
		if runErr != nil {
			status = 1
		}
		_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
		return
	}
}

func knockFallbackTestKey(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func TestKnockFallbackInstallsSessionKeyOnHost(t *testing.T) {
	home := t.TempDir()
	keys := filepath.Join(home, ".ssh", "authorized_keys")
	if err := os.MkdirAll(filepath.Dir(keys), 0700); err != nil {
		t.Fatal(err)
	}
	existing := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIBexistingkeyexistingkeyexistingkeyexistingkey0000 someone@example"
	if err := os.WriteFile(keys, []byte(existing+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := startKnockFallbackKeyHost(t, "vivibit", "secret", home)
	account := knockFallbackAccount{name: "vivibit", password: "secret"}
	id := strings.Repeat("a", 32)
	expiry := time.Now().Add(30 * time.Minute)
	cleanup, err := knockFallbackInstallKey(t.Context(), target, account, id, knockFallbackTestKey(t), expiry)
	if err != nil {
		t.Fatalf("install the session key: %v", err)
	}
	raw, err := os.ReadFile(keys)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 2 {
		t.Fatalf("the session key must join the existing entries: %q", string(raw))
	}
	if lines[0] != existing {
		t.Fatalf("the existing entry must stay untouched: %q", lines[0])
	}
	entry := lines[1]
	for _, want := range []string{"restrict,pty,", "from=\"127.0.0.1\",", "expiry-time=\"", "knock:" + id} {
		if !strings.Contains(entry, want) {
			t.Fatalf("the session entry must contain %q: %q", want, entry)
		}
	}
	if want := "expiry-time=\"" + expiry.UTC().Format("20060102150405") + "Z\""; !strings.Contains(entry, want) {
		t.Fatalf("the session entry must expire at %s: %q", want, entry)
	}
	if err := cleanup(); err != nil {
		t.Fatalf("withdraw the session key: %v", err)
	}
	raw, err = os.ReadFile(keys)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "knock:"+id) {
		t.Fatalf("the session key must be withdrawn: %q", string(raw))
	}
	if !strings.Contains(string(raw), existing) {
		t.Fatalf("the existing entry must survive the withdrawal: %q", string(raw))
	}
}

func TestKnockFallbackInstallRejectsInvalidKey(t *testing.T) {
	home := t.TempDir()
	target := startKnockFallbackKeyHost(t, "vivibit", "secret", home)
	account := knockFallbackAccount{name: "vivibit", password: "secret"}
	if _, err := knockFallbackInstallKey(t.Context(), target, account, strings.Repeat("b", 32),
		"not-a-key", time.Now().Add(time.Minute)); err == nil {
		t.Fatal("an invalid public key must be rejected")
	}
}
