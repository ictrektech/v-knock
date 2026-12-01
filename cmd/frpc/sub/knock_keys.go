package sub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
)

func openKnockSSHBridge(ctx context.Context, target netip.AddrPort, source net.IP) (net.Listener, error) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	dialer := net.Dialer{Timeout: 3 * time.Second, LocalAddr: &net.TCPAddr{IP: source}}
	context.AfterFunc(ctx, func() { _ = listener.Close() })
	go func() {
		for {
			incoming, err := listener.Accept()
			if err != nil {
				return
			}
			go bridgeKnockSSH(ctx, &dialer, target.String(), incoming)
		}
	}()
	return listener, nil
}

func bridgeKnockSSH(ctx context.Context, dialer *net.Dialer, target string, incoming net.Conn) {
	defer incoming.Close()
	upstream, err := dialer.DialContext(ctx, "tcp4", target)
	if err != nil {
		return
	}
	defer upstream.Close()
	stop := context.AfterFunc(ctx, func() {
		_ = incoming.Close()
		_ = upstream.Close()
	})
	defer stop()
	finished := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(incoming, upstream); finished <- struct{}{} }()
	go func() { _, _ = io.Copy(upstream, incoming); finished <- struct{}{} }()
	<-finished
	// Closing both connections also interrupts the other copy.
}

func installKnockKey(path, id, publicKey string, keyExpiry time.Time, source net.IP, uid int) (func() error, error) {
	key, _, opts, rest, err := ssh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil || key.Type() != ssh.KeyAlgoED25519 || len(opts) != 0 || len(rest) != 0 {
		return nil, errors.New("session is missing a valid Ed25519 public key")
	}
	tag := " knock:" + id
	expires := keyExpiry.Local().Format("20060102150405")
	hostRestriction := `from="` + source.String() + `"`
	line := fmt.Sprintf("restrict,pty,%s,expiry-time=\"%s\" %s%s", hostRestriction, expires,
		strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key))), tag)
	if err := updateKnockKeys(path, tag, hostRestriction, line, uid); err != nil {
		return nil, err
	}
	return func() error { return updateKnockKeys(path, tag, "", "", uid) }, nil
}

func updateKnockKeys(path, tag, hostRestriction, replacement string, uid int) error {
	unlock, err := lockKnockKeys(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var next bytes.Buffer
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		index := strings.LastIndex(line, " knock:")
		if index < 0 || !knockSessionID.MatchString(line[index+7:]) {
			return errors.New("refusing to edit an authorization file containing unrelated entries")
		}
		if strings.HasSuffix(line, tag) {
			if replacement != "" {
				return errors.New("session key is already installed")
			}
			continue
		}
		if hostRestriction != "" && strings.Contains(line, hostRestriction) {
			return errors.New("temporary SSH address is already in use")
		}
		next.WriteString(line + "\n")
	}
	if replacement != "" {
		next.WriteString(replacement + "\n")
	}
	if next.Len() == 0 {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".knock-keys-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if uid >= 0 {
		// sshd reads as the login account. Keep the file root-owned so the
		// account cannot modify its session grants.
		if err := file.Chmod(0644); err != nil {
			_ = file.Close()
			return err
		}
	}
	_, writeErr := file.Write(next.Bytes())
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}
