package sub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	osuser "os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
)

type knockAccount struct {
	name, keyFile string
	uid           int
}

const (
	managedKnockUser   = "vos_support"
	managedKnockMarker = "VOS Knock managed support"
	managedKnockRule   = "vos_support ALL=(ALL:ALL) NOPASSWD: ALL\n"
)

var knockSudoMu sync.Mutex

func knockPasswordlessSudo(ctx context.Context, name string) bool {
	probe, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	output, err := exec.CommandContext(probe, "/usr/bin/sudo", "-n", "-u", name, "--",
		"/usr/bin/sudo", "-n", "/usr/bin/id", "-u").Output()
	return err == nil && strings.TrimSpace(string(output)) == "0"
}

func managedKnockAccounts(ctx context.Context) []knockAccount {
	var accounts []knockAccount
	for _, name := range []string{managedKnockUser} {
		user, err := osuser.Lookup(name)
		if err != nil {
			continue
		}
		uid, err := strconv.Atoi(user.Uid)
		if err != nil || uid <= 0 {
			continue
		}
		if knockPasswordlessSudo(ctx, name) {
			accounts = append(accounts, knockAccount{name: name, uid: uid})
		}
	}
	return accounts
}

func ensureKnockHostGroups(ctx context.Context, user *osuser.User) error {
	current, err := user.GroupIds()
	if err != nil {
		return err
	}
	var missing []string
	for _, name := range []string{"sudo", "docker"} {
		group, err := osuser.LookupGroup(name)
		if err != nil {
			return fmt.Errorf("required host group %s is unavailable: %w", name, err)
		}
		if !slices.Contains(current, group.Gid) {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		if err := exec.CommandContext(ctx, "/usr/sbin/usermod", "-aG", strings.Join(missing, ","), user.Username).Run(); err != nil {
			return fmt.Errorf("add managed vos_support groups: %w", err)
		}
	}
	return nil
}

func ensureKnockHostAccount(ctx context.Context) error {
	knockSudoMu.Lock()
	defer knockSudoMu.Unlock()

	user, err := osuser.Lookup(managedKnockUser)
	var missing osuser.UnknownUserError
	if errors.As(err, &missing) {
		// Recreate the managed login without inheriting a deleted account's home directory.
		if err := exec.CommandContext(ctx, "/usr/sbin/useradd", "--system", "--no-create-home",
			"--home-dir", "/", "--comment", managedKnockMarker, "--shell", "/bin/bash", managedKnockUser).Run(); err != nil {
			return fmt.Errorf("create managed vos_support account: %w", err)
		}
		user, err = osuser.Lookup(managedKnockUser)
	}
	if err != nil || user.Uid == "0" || user.Name != managedKnockMarker {
		return errors.New("vos_support does not match the managed host account")
	}
	status, err := exec.CommandContext(ctx, "/usr/bin/passwd", "-S", managedKnockUser).Output()
	fields := strings.Fields(string(status))
	if err != nil || len(fields) < 2 || fields[0] != managedKnockUser || fields[1] != "L" {
		return errors.New("the managed vos_support password must be locked")
	}
	if err := ensureKnockHostGroups(ctx, user); err != nil {
		return err
	}
	if knockPasswordlessSudo(ctx, managedKnockUser) {
		return nil
	}
	const directory = "/etc/sudoers.d"
	path := filepath.Join(directory, "vos-knock-support")
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		return errors.New("existing vos_support sudo policy needs host administrator attention")
	}
	temporary, err := os.CreateTemp(directory, ".vos-knock-")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	_, writeErr := io.WriteString(temporary, managedKnockRule)
	if err := errors.Join(writeErr, temporary.Chmod(0440), temporary.Close()); err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, "/usr/sbin/visudo", "-cf", temporary.Name()).Run(); err != nil {
		return fmt.Errorf("validate vos_support sudo policy: %w", err)
	}
	if err := os.Link(temporary.Name(), path); err != nil {
		return err
	}
	if !knockPasswordlessSudo(ctx, managedKnockUser) {
		return errors.Join(errors.New("installed vos_support rule did not grant passwordless sudo"), os.Remove(path))
	}
	return nil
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

func knockEnsureHostAccountCommand() *cobra.Command {
	return &cobra.Command{
		Use: "ensure-host-account", Short: "Provision the dedicated VOS host support account", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Geteuid() != 0 {
				return errors.New("host account provisioning requires root")
			}
			return ensureKnockHostAccount(cmd.Context())
		},
	}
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
