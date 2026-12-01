package sub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
		knockDurationCommand("start-ssh", 1),
		knockDurationCommand("approve-ssh", 2),
		knockWatchSSHCommand(),
		knockRelayCommand(),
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
	base, err := url.Parse(os.Getenv("KNOCK_API_URL"))
	if err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return fmt.Errorf("KNOCK_API_URL must be an HTTPS URL or a loopback HTTP URL")
	}
	ip := net.ParseIP(base.Hostname())
	if base.Scheme != "https" && !(base.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return fmt.Errorf("KNOCK_API_URL must use HTTPS outside loopback")
	}
	token := os.Getenv("KNOCK_DEVICE_TOKEN")
	if token == "" {
		return fmt.Errorf("KNOCK_DEVICE_TOKEN is required")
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
	client := &http.Client{
		Timeout:       5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Knock API returned HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(output, io.LimitReader(resp.Body, 64<<10))
	return err
}

func knockDurationCommand(action string, argsCount int) *cobra.Command {
	usage := action + " MINUTES"
	if argsCount == 2 {
		usage = action + " SESSION_ID MINUTES"
	}
	return &cobra.Command{
		Use:  usage,
		Args: cobra.ExactArgs(argsCount),
		RunE: func(cmd *cobra.Command, args []string) error {
			cmd.SilenceUsage = true
			duration, err := strconv.Atoi(args[argsCount-1])
			if err != nil || duration < 1 || duration > 120 {
				return fmt.Errorf("duration must be 1 to 120 minutes")
			}
			path := sessionsPath + "/" + action
			if argsCount == 2 {
				if !knockSessionID.MatchString(args[0]) {
					return fmt.Errorf("invalid session ID")
				}
				path = sessionsPath + "/" + args[0] + "/" + action
			}
			body, _ := json.Marshal(map[string]int{"duration_minutes": duration})
			return knockRequest(cmd.Context(), "POST", path, bytes.NewReader(body), cmd.OutOrStdout())
		},
	}
}
