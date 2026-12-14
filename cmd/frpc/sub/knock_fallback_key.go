package sub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"regexp"
	"strconv"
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
	// serverVersion identifies the host SSH service, because the service
	// decides which key formats it accepts.
	serverVersion string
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
	expires, err := knockFallbackExpiry(ctx, host, expiry)
	if err != nil {
		_ = host.client.Close()
		return nil, err
	}
	line := knockFallbackKeyLine(id, key, expires, host.source)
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
// host sees for this container and expires with the session.
func knockFallbackKeyLine(id string, key ssh.PublicKey, expires string, source net.IP) string {
	restriction := ""
	if source != nil && !source.IsUnspecified() {
		restriction = `from="` + source.String() + `",`
	}
	return fmt.Sprintf("restrict,pty,%sexpiry-time=\"%s\" %s knock:%s",
		restriction, expires, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), id)
}

// OpenSSH reads the expiry time in the system time zone of the host, unless
// the value carries the Z suffix, which only OpenSSH 9.2 and newer accept. A
// host that runs an older service drops the whole entry, so the application
// reads the host clock and uses the format that host understands.
var knockOpenSSHVersion = regexp.MustCompile(`OpenSSH_(\d+)\.(\d+)`)

// knockFallbackUTCExpiry reports whether the host SSH service accepts an
// expiry time in UTC.
func knockFallbackUTCExpiry(serverVersion string) bool {
	match := knockOpenSSHVersion.FindStringSubmatch(serverVersion)
	if match == nil {
		return true
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	return major > 9 || (major == 9 && minor >= 2)
}

// knockFallbackExpiry returns the expiry in the format the host SSH service
// understands.
func knockFallbackExpiry(ctx context.Context, host *knockFallbackHost, expiry time.Time) (string, error) {
	if knockFallbackUTCExpiry(host.serverVersion) {
		return expiry.UTC().Format("20060102150405") + "Z", nil
	}
	epoch, offset, err := knockFallbackHostClock(ctx, host)
	if err != nil {
		return "", err
	}
	remaining := int64(expiry.Sub(time.Now().UTC()).Seconds())
	local := time.Unix(epoch+remaining, 0).UTC().Add(time.Duration(offset) * time.Second)
	return local.Format("20060102150405"), nil
}

// knockFallbackHostClock reads the host clock and its time zone offset.
func knockFallbackHostClock(ctx context.Context, host *knockFallbackHost) (int64, int, error) {
	output, err := knockFallbackRunScriptOutput(ctx, host, `printf '%s %s\n' "$(date +%s)" "$(date +%z)"`)
	if err != nil {
		return 0, 0, errors.New("cannot read the host clock")
	}
	fields := strings.Fields(output)
	if len(fields) != 2 {
		return 0, 0, errors.New("the host did not report its clock")
	}
	epoch, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil {
		return 0, 0, errors.New("the host reported an invalid clock")
	}
	offset, err := knockFallbackTimeZone(fields[1])
	if err != nil {
		return 0, 0, err
	}
	return epoch, offset, nil
}

// knockFallbackTimeZone converts a "+0800" style offset into seconds.
func knockFallbackTimeZone(value string) (int, error) {
	if len(value) != 5 || (value[0] != '+' && value[0] != '-') {
		return 0, errors.New("the host reported an invalid time zone")
	}
	hours, err := strconv.Atoi(value[1:3])
	if err != nil {
		return 0, errors.New("the host reported an invalid time zone")
	}
	minutes, err := strconv.Atoi(value[3:5])
	if err != nil {
		return 0, errors.New("the host reported an invalid time zone")
	}
	offset := hours*3600 + minutes*60
	if value[0] == '-' {
		offset = -offset
	}
	return offset, nil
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
	return &knockFallbackHost{client: ssh.NewClient(client, channels, requests), conn: conn, source: source,
		serverVersion: string(client.ServerVersion())}, nil
}

// knockFallbackRunScript runs a shell script on the host as the account.
func knockFallbackRunScript(ctx context.Context, host *knockFallbackHost, script string) error {
	_, err := knockFallbackRunScriptOutput(ctx, host, script)
	return err
}

// knockFallbackRunScriptOutput runs a shell script on the host as the account
// and returns what it printed. The output is read until the host closes the
// channel, because the exit status may arrive before the last output.
func knockFallbackRunScriptOutput(ctx context.Context, host *knockFallbackHost, script string) (string, error) {
	session, err := host.client.NewSession()
	if err != nil {
		return "", err
	}
	defer session.Close()
	var failures bytes.Buffer
	session.Stderr = &failures
	stdout, err := session.StdoutPipe()
	if err != nil {
		return "", err
	}
	session.Stdin = strings.NewReader(script)
	_ = host.conn.SetDeadline(time.Now().Add(knockFallbackKeyTimeout))
	defer host.conn.SetDeadline(time.Time{})
	if err := session.Start("sh -s"); err != nil {
		return "", err
	}
	output, readErr := io.ReadAll(stdout)
	runErr := session.Wait()
	if runErr != nil {
		if message := strings.TrimSpace(failures.String()); message != "" {
			return "", fmt.Errorf("host command failed: %s", message)
		}
		return "", runErr
	}
	if readErr != nil {
		return "", readErr
	}
	return string(output), nil
}
