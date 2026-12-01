package sub

import (
	"crypto/ed25519"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestKnockAccountKeysRevokedTogether(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	accounts := []knockAccount{
		{name: "vos_support", keyFile: filepath.Join(t.TempDir(), "knock_authorized_keys"), uid: -1},
		{name: "second-test-account", keyFile: filepath.Join(t.TempDir(), "knock_authorized_keys"), uid: -1},
	}
	const id = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	publicKey := string(ssh.MarshalAuthorizedKey(key))
	install := func(list []knockAccount) (func() error, error) {
		return installKnockAccountKeys(list, id, publicKey, time.Now().Add(time.Hour), net.ParseIP("127.0.0.2"))
	}
	remove, err := install(accounts)
	if err != nil {
		t.Fatal(err)
	}
	for _, account := range accounts {
		if _, err := os.Stat(account.keyFile); err != nil {
			t.Fatal(err)
		}
	}
	if err := remove(); err != nil {
		t.Fatal(err)
	}
	broken := knockAccount{name: "second-test-account", keyFile: filepath.Join(t.TempDir(), "absent", "knock_authorized_keys"), uid: -1}
	if _, err := install([]knockAccount{accounts[0], broken}); err == nil {
		t.Fatal("missing second key directory should fail the session")
	}
	for _, account := range accounts {
		if _, err := os.Stat(account.keyFile); !os.IsNotExist(err) {
			t.Fatalf("key for %s is still present after revocation or rollback", account.name)
		}
	}
}
