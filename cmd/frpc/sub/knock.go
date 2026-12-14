package sub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const sessionsPath = "/api/v1/sessions"

var knockSessionID = regexp.MustCompile("^[0-9a-f]{32}$")

func init() {
	knock := &cobra.Command{
		Use:   "knock",
		Short: "Manage a device's temporary support request",
	}
	knock.AddCommand(
		knockCommand("start", "POST", "", cobra.NoArgs),
		knockCommand("list", "GET", "", cobra.NoArgs),
		knockCommand("approve", "POST", "/approve", cobra.ExactArgs(1)),
		knockCommand("deny", "POST", "/deny", cobra.ExactArgs(1)),
		knockCommand("end", "POST", "/end", cobra.ExactArgs(1)),
	)
	knock.AddCommand(
		knockSSHCommand(),
		knockStartCommand(),
		knockCommand("approve-ssh", "POST", "/approve-ssh", cobra.ExactArgs(1)),
		knockWatchSSHCommand(),
		knockAccountsCommand(),
		knockEnsureHostAccountCommand(),
		knockRelayCommand(),
		knockAppCommand(),
		knockDeviceUUIDCommand(),
		knockRegisterDeviceCommand(),
		knockEnrollDeviceCommand(),
		knockSelfEnrollDeviceCommand(),
		knockBootstrapDeviceCommand(),
		knockProbeHostAccountCommand(),
	)
	rootCmd.AddCommand(knock)
}

func knockCommand(action, method, suffix string, argsValidator cobra.PositionalArgs) *cobra.Command {
	usage := action
	if suffix != "" {
		usage += " SESSION_ID"
	}
	return &cobra.Command{
		Use:  usage,
		Args: argsValidator,
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			path := sessionsPath
			if suffix != "" {
				if !knockSessionID.MatchString(args[0]) {
					return fmt.Errorf("invalid session ID")
				}
				path += "/" + args[0] + suffix
			}
			return sendKnockRequest(cmd, method, path)
		},
	}
}

func sendKnockRequest(cmd *cobra.Command, method, path string) error {
	return knockRequest(cmd.Context(), method, path, nil, cmd.OutOrStdout())
}

func knockRequest(ctx context.Context, method, path string, body io.Reader, output io.Writer) error {
	token := os.Getenv("KNOCK_DEVICE_TOKEN")
	if file := knockManagedFile("KNOCK_DEVICE_TOKEN_FILE"); file != "" {
		raw, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("device authentication is not provisioned")
		}
		token = strings.TrimSpace(string(raw))
	}
	if token == "" {
		return fmt.Errorf("KNOCK_DEVICE_TOKEN is required")
	}

	return knockRequestWithCredential(ctx, method, path, body, output, token)
}

func knockRequestWithCredential(ctx context.Context, method, path string, body io.Reader, output io.Writer, token string) error {
	apiURL := os.Getenv("KNOCK_API_URL")
	if path := knockManagedFile("KNOCK_API_URL_FILE"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("support service is not provisioned")
		}
		apiURL = strings.TrimSpace(string(raw))
	}
	base, err := url.Parse(apiURL)
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return fmt.Errorf("KNOCK_API_URL must be an HTTPS URL or a loopback HTTP URL")
	}
	ip := net.ParseIP(base.Hostname())
	if base.Scheme != "https" && !(base.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return fmt.Errorf("KNOCK_API_URL must use HTTPS outside loopback")
	}

	base.Path = strings.TrimRight(base.Path, "/") + path
	req, err := http.NewRequestWithContext(ctx, method, base.String(), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client, cleanup, err := knockHTTPForControl(base)
	if err != nil {
		return err
	}
	defer cleanup()
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return knockStatusError(resp.StatusCode)
	}
	_, err = io.Copy(output, io.LimitReader(resp.Body, 64<<10))
	return err
}

func knockStartCommand() *cobra.Command {
	return &cobra.Command{
		Use:  "start-ssh MINUTES",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			duration, err := strconv.Atoi(args[0])
			if err != nil || duration < 1 || int64(duration) > math.MaxInt64/int64(time.Minute) {
				return fmt.Errorf("duration must be a positive number of minutes in the supported time range")
			}
			body, _ := json.Marshal(map[string]int{"duration_minutes": duration})
			return knockRequest(cmd.Context(), "POST", sessionsPath+"/start-ssh", bytes.NewReader(body), cmd.OutOrStdout())
		},
	}
}

type knockStatusError int

func (status knockStatusError) Error() string {
	return fmt.Sprintf("Knock API returned HTTP %d", int(status))
}
