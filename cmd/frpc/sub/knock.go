package sub

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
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
	req, err := http.NewRequestWithContext(cmd.Context(), method, base.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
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
	_, err = io.Copy(cmd.OutOrStdout(), io.LimitReader(resp.Body, 64<<10))
	return err
}
