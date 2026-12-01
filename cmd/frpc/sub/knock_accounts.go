package sub

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type knockAccount struct {
	name, keyFile string
	uid           int
}

func managedKnockAccounts(ctx context.Context) []knockAccount {
	var accounts []knockAccount
	for _, name := range []string{"vos_support"} {
		user, err := osuser.Lookup(name)
		if err != nil {
			continue
		}
		uid, err := strconv.Atoi(user.Uid)
		if err != nil || uid <= 0 {
			continue
		}
		probe, stop := context.WithTimeout(ctx, 2*time.Second)
		output, err := exec.CommandContext(probe, "/usr/bin/sudo", "-n", "-u", name, "--",
			"/usr/bin/sudo", "-n", "/usr/bin/id", "-u").Output()
		stop()
		if err == nil && strings.TrimSpace(string(output)) == "0" {
			accounts = append(accounts, knockAccount{name: name, uid: uid})
		}
	}
	return accounts
}

func knockAccounts(ctx context.Context) ([]knockAccount, bool, error) {
	if directory := os.Getenv("KNOCK_SSH_KEYS_DIR"); directory != "" {
		if !filepath.IsAbs(directory) || os.Geteuid() != 0 {
			return nil, true, errors.New("managed SSH accounts require a root-run watcher and an absolute keys directory")
		}
		if err := os.MkdirAll(directory, 0711); err != nil {
			return nil, true, err
		}
		accounts := managedKnockAccounts(ctx)
		if len(accounts) == 0 {
			return nil, true, errors.New("vos_support did not pass the host sudo check")
		}
		for i := range accounts {
			accounts[i].keyFile = filepath.Join(directory, accounts[i].name, "knock_authorized_keys")
			if err := os.Mkdir(filepath.Dir(accounts[i].keyFile), 0711); err != nil && !errors.Is(err, os.ErrExist) {
				return nil, true, err
			}
		}
		return accounts, true, nil
	}
	user, key := os.Getenv("KNOCK_SSH_USER"), os.Getenv("KNOCK_SSH_KEY_FILE")
	if !knockSSHUser.MatchString(user) || user == "root" ||
		!filepath.IsAbs(key) || filepath.Base(key) != "knock_authorized_keys" {
		return nil, false, errors.New("configure a dedicated non-root user and an absolute knock_authorized_keys file")
	}
	return []knockAccount{{name: user, keyFile: key, uid: -1}}, false, nil
}

func knockAccountsCommand() *cobra.Command {
	return &cobra.Command{Use: "ssh-users", Short: "List eligible host SSH accounts", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			accounts := managedKnockAccounts(cmd.Context())
			if len(accounts) == 0 {
				return errors.New("vos_support did not pass the host sudo check")
			}
			for _, account := range accounts {
				if _, err := io.WriteString(cmd.OutOrStdout(), account.name+"\n"); err != nil {
					return err
				}
			}
			return nil
		}}
}

func installKnockAccountKeys(accounts []knockAccount, id, key string, expiry time.Time, source net.IP) (func() error, error) {
	var cleanups []func() error
	cleanup := func() error {
		var err error
		for _, remove := range cleanups {
			err = errors.Join(err, remove())
		}
		return err
	}
	for _, account := range accounts {
		remove, err := installKnockKey(account.keyFile, id, key, expiry, source, account.uid)
		if err != nil {
			return nil, errors.Join(err, cleanup())
		}
		cleanups = append(cleanups, remove)
	}
	return cleanup, nil
}
