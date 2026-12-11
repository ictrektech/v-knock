package sub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

// The fallback path has no host agent, so the application container cannot
// write the host account's authorized_keys file itself. The container can
// authenticate with the built-in account password, so it installs the session
// key over the host SSH service and withdraws it when the session ends. The
// entry carries the same limits the host agent applies: a tagged line, a
// source restriction and an expiry.

const knockFallbackKeyTimeout = 15 * time.Second

// knockFallbackHost is an authenticated connection to the host SSH service.
type knockFallbackHost struct {
	client *ssh.Client
	conn   net.Conn
	source net.IP
}

// knockFallbackInstallKey adds the session public key to the host account and
// returns the cleanup that withdraws it again.
func knockFallbackInstallKey(ctx context.Context, target netip.AddrPort, account knockFallbackAccount,
	id, publicKey string, expiry time.Time) (func() error, error) {
	key, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil || key.Type() != ssh.KeyAlgoED25519 || len(opts) != 0 || len(rest) != 0 {
		return nil, errors.New("session is missing a valid Ed25519 public key")
	}
	host, err := knockFallbackDial(ctx, target, account)
	if err != nil {
		return nil, err
	}
	line := knockFallbackKeyLine(id, key, expiry, host.source)
	if err := knockFallbackRunScript(ctx, host, knockFallbackKeyScript(id, line)); err != nil {
		_ = host.client.Close()
		return nil, err
	}
	return func() error {
		defer host.client.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return knockFallbackRunScript(cleanup, host, knockFallbackKeyCleanupScript(id))
	}, nil
}

// knockFallbackKeyLine builds the authorized_keys entry. It mirrors the entry
// the host agent writes: the key is restricted, limited to the address the
// host sees for this container and expires with the session. OpenSSH reads a
// trailing Z as UTC, so the expiry does not depend on the timezone of the
// container or of the host.
func knockFallbackKeyLine(id string, key ssh.PublicKey, expiry time.Time, source net.IP) string {
	restriction := ""
	if source != nil && !source.IsUnspecified() {
		restriction = `from="` + source.String() + `",`
	}
	expires := expiry.UTC().Format("20060102150405") + "Z"
	return fmt.Sprintf("restrict,pty,%sexpiry-time=\"%s\" %s knock:%s",
		restriction, expires, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), id)
}

// knockFallbackKeyScript keeps every other entry and replaces only the line
// this session owns.
func knockFallbackKeyScript(id, line string) string {
	return strings.Join([]string{
		"set -e",
		"umask 077",
		`dir="$HOME/.ssh"`,
		`file="$dir/authorized_keys"`,
		`mkdir -p "$dir"`,
		`chmod 700 "$dir"`,
		`touch "$file"`,
		`chmod 600 "$file"`,
		`tmp="$file.knock.$$"`,
		`grep -v ' knock:` + id + `$' "$file" > "$tmp" || true`,
		`printf '%s\n' '` + line + `' >> "$tmp"`,
		`chmod 600 "$tmp"`,
		`mv "$tmp" "$file"`,
	}, "\n")
}

// knockFallbackKeyCleanupScript withdraws the session entry and leaves every
// other entry untouched.
func knockFallbackKeyCleanupScript(id string) string {
	return strings.Join([]string{
		"set -e",
		`file="$HOME/.ssh/authorized_keys"`,
		`[ -f "$file" ] || exit 0`,
		`tmp="$file.knock.$$"`,
		`grep -v ' knock:` + id + `$' "$file" > "$tmp" || true`,
		`chmod 600 "$tmp" || true`,
		`mv "$tmp" "$file"`,
	}, "\n")
}

// knockFallbackDial authenticates with the built-in account password. The
// password already crosses this connection, so the host key is not pinned.
func knockFallbackDial(ctx context.Context, target netip.AddrPort, account knockFallbackAccount) (*knockFallbackHost, error) {
	dialer := net.Dialer{Timeout: 4 * time.Second}
	conn, err := dialer.DialContext(ctx, "tcp", target.String())
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(knockFallbackKeyTimeout))
	client, channels, requests, err := ssh.NewClientConn(conn, target.String(), &ssh.ClientConfig{
		User:            account.name,
		Auth:            knockFallbackAuthMethods(account),
		HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return nil },
		Timeout:         knockFallbackKeyTimeout,
	})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	var source net.IP
	if addr, ok := conn.LocalAddr().(*net.TCPAddr); ok {
		source = addr.IP
	}
	return &knockFallbackHost{client: ssh.NewClient(client, channels, requests), conn: conn, source: source}, nil
}

// knockFallbackRunScript runs a shell script on the host as the account.
func knockFallbackRunScript(ctx context.Context, host *knockFallbackHost, script string) error {
	session, err := host.client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()
	var output bytes.Buffer
	session.Stdout = &output
	session.Stderr = &output
	session.Stdin = strings.NewReader(script)
	_ = host.conn.SetDeadline(time.Now().Add(knockFallbackKeyTimeout))
	defer host.conn.SetDeadline(time.Time{})
	if err := session.Run("sh -s"); err != nil {
		if message := strings.TrimSpace(output.String()); message != "" {
			return fmt.Errorf("host command failed: %s", message)
		}
		return err
	}
	return nil
}
