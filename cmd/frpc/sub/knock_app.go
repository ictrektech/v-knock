package sub

import (
	"bytes"
	"context"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

//go:embed knockui/*
var knockUI embed.FS

const knockAppID = "com.ictrek.v-knock"

func knockAppCommand() *cobra.Command {
	return &cobra.Command{Use: "app", Short: "Serve the VOS device support page", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// The platform only writes the managed credentials when it
			// installs the application, so the application keeps its own
			// copy and survives a platform restart.
			syncKnockManagedCredentials()
			// A device that never ran the host installer has no platform
			// credentials, so the application provisions itself before it
			// serves a session.
			if state, err := bootstrapKnockDevice(cmd.Context()); err != nil {
				slog.Info("Knock device provisioning did not finish", "reason", err.Error())
			} else if state.DeviceID != "" {
				slog.Info("Knock device provisioned", "device_id", state.DeviceID)
			}
			userinfo, err := url.Parse(os.Getenv("KNOCK_VOS_USERINFO"))
			if err != nil || userinfo == nil || userinfo.Host == "" ||
				(userinfo.Scheme != "http" && userinfo.Scheme != "https") || userinfo.User != nil {
				return errors.New("configure the VOS OAuth2 userinfo endpoint")
			}
			if sealed := os.Getenv("KNOCK_ENCRYPTED_RELAY_CONFIG"); sealed != "" && os.Getenv("KNOCK_BOOTSTRAP_CONTROL_URL") == "" {
				if _, err := openManagedRelay(sealed); err != nil {
					cmd.PrintErrln("Knock relay: " + err.Error())
				}
			}
			address := os.Getenv("KNOCK_APP_LISTEN")
			if address == "" {
				address = "127.0.0.1:8096"
			}
			ui, err := fs.Sub(knockUI, "knockui")
			if err != nil {
				return err
			}
			deviceUUID := ""
			if path := os.Getenv(knockUUIDFileEnv); path != "" {
				if os.Getenv("KNOCK_BOOTSTRAP_CONTROL_URL") != "" {
					deviceUUID, err = readKnockDeviceUUID(path)
				} else {
					deviceUUID, err = ensureKnockDeviceUUID(path)
				}
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
			}
			fallback, fallbackErr := newKnockFallbackResolver()
			if fallbackErr != nil {
				slog.Info("Knock host account fallback is not available", "reason", fallbackErr.Error())
			}
			handler := &knockApp{userinfo: userinfo.String(), preflight: os.Getenv(knockPreflightEnv), deviceUUID: deviceUUID, historyFile: os.Getenv("KNOCK_HISTORY_FILE"), fallback: fallback, client: &http.Client{
				Timeout:       4 * time.Second,
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			}}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /about.json", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Cache-Control", "no-store")
				_ = json.NewEncoder(w).Encode(map[string]string{"version": os.Getenv("KNOCK_APP_VERSION"), "image": os.Getenv("KNOCK_APP_IMAGE")})
			})
			mux.Handle("/api/knock/", handler)
			mux.Handle("/", http.FileServer(http.FS(ui)))
			server := &http.Server{Addr: address, Handler: mux, ReadTimeout: 6 * time.Second, WriteTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			go knockBootstrapWorker(ctx)
			go func() {
				<-ctx.Done()
				shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_ = server.Shutdown(shutdown)
			}()
			if fallback != nil {
				// The host agent owns the sessions while it runs. The container
				// takes them over when the device never had one.
				go knockFallbackBroker(ctx, os.Getenv(knockPreflightEnv), fallback)
			}
			err = server.ListenAndServe()
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		},
	}
}

type knockApp struct {
	userinfo    string
	client      *http.Client
	historyFile string
	historyMu   sync.Mutex
	preflight   string
	deviceUUID  string
	fallback    *knockFallbackResolver
}

func (a *knockApp) checkAdmin(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	parts := strings.Split(token, ".")
	if !ok || len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var tokenClaims struct {
		ClientID  string `json:"client_id"`
		Audience  string `json:"aud"`
		Subject   string `json:"sub"`
		TokenType string `json:"token_type"`
	}
	if json.Unmarshal(raw, &tokenClaims) != nil || tokenClaims.ClientID != knockAppID ||
		tokenClaims.Audience != knockAppID || tokenClaims.Subject == "" || tokenClaims.TokenType != "Bearer" {
		return false
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, a.userinfo, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := a.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var user struct {
		Role    string `json:"role_code"`
		Subject string `json:"sub"`
		Enable  int    `json:"enable"`
	}
	return resp.StatusCode == http.StatusOK &&
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&user) == nil &&
		user.Subject == tokenClaims.Subject && user.Enable == 1 &&
		(user.Role == "system_admin" || user.Role == "platform_admin")
}

func (a *knockApp) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json")
	if !a.checkAdmin(r) {
		appError(w, http.StatusForbidden, "vos_admin_required")
		return
	}
	path := strings.TrimPrefix(r.URL.Path, "/api/knock")
	switch {
	case path == "/history" && r.Method == http.MethodGet:
		a.localHistory(w)
	case path == "/device" && r.Method == http.MethodGet:
		mode, account := a.accessMode()
		_ = json.NewEncoder(w).Encode(struct {
			UUID              string `json:"uuid"`
			HostSetupRequired bool   `json:"host_setup_required,omitempty"`
			AccessMode        string `json:"access_mode,omitempty"`
			HostAccount       string `json:"host_account,omitempty"`
		}{enrolledKnockUUID(a.deviceUUID), knockHostSetupRequired(a.preflight), mode, account})
	case path == "/relay":
		a.relaySettings(w, r)
	case path == "/sessions" && r.Method == http.MethodGet:
		a.sessionRequest(w, r, "", nil)
	case path == "/sessions/start-ssh" && r.Method == http.MethodPost:
		if !a.prepareSupport(w, r) {
			return
		}
		a.sessionRequest(w, r, "/start-ssh", http.MaxBytesReader(w, r.Body, 1024))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/sessions/"):
		id, action, ok := strings.Cut(strings.TrimPrefix(path, "/sessions/"), "/")
		if !ok || !knockSessionID.MatchString(id) || (action != "approve-ssh" && action != "deny" && action != "end" && action != "received") {
			appError(w, http.StatusNotFound, "not_found")
			return
		}
		if action == "approve-ssh" && !a.prepareSupport(w, r) {
			return
		}
		a.sessionRequest(w, r, "/"+id+"/"+action, nil)
	default:
		appError(w, http.StatusNotFound, "not_found")
	}
}

// accessMode reports how this device reaches the host during a session.
func (a *knockApp) accessMode() (string, string) {
	if a.preflight != "" && !knockHostSetupRequired(a.preflight) {
		// The device was upgraded: the host agent owns the sessions again and
		// the managed account replaces the built-in one.
		if a.fallback != nil {
			a.fallback.recordAsync(knockFallbackModeHostAgent, managedKnockUser)
		}
		return "host_agent", ""
	}
	if a.fallback == nil {
		return "", ""
	}
	account := a.fallback.known()
	if account != "" {
		a.fallback.recordAsync(knockFallbackModeHostAccount, account)
	}
	return "host_account", account
}

// supportReady reports whether this device can serve a support session. The
// host agent is preferred. Without it the device falls back to a built-in
// host account, and the session fails closed when no account is accepted.
func (a *knockApp) supportReady(ctx context.Context) bool {
	if verifyKnockHost(ctx, a.preflight) {
		return true
	}
	if a.fallback == nil {
		return false
	}
	_, err := a.fallback.confirm(ctx)
	return err == nil
}

func (a *knockApp) prepareSupport(w http.ResponseWriter, r *http.Request) bool {
	if !a.supportReady(r.Context()) {
		appError(w, http.StatusServiceUnavailable, "support_host_not_ready")
		return false
	}
	if err := reportKnockDeviceUUID(r.Context(), enrolledKnockUUID(a.deviceUUID)); err != nil {
		appError(w, http.StatusServiceUnavailable, "support_device_identity_unavailable")
		return false
	}
	return true
}

func (a *knockApp) sessionRequest(w http.ResponseWriter, r *http.Request, path string, body io.Reader) {
	endID := ""
	if r.Method == http.MethodPost && strings.HasSuffix(path, "/end") {
		endID = strings.TrimSuffix(strings.TrimPrefix(path, "/"), "/end")
		slog.Info("Knock support end requested", "source", "vos_admin", "session_id", endID)
	}
	var response bytes.Buffer
	if err := knockRequest(r.Context(), r.Method, sessionsPath+path, body, &response); err != nil {
		if endID != "" {
			slog.Warn("Knock support end not confirmed", "source", "vos_admin", "session_id", endID, "reason", knockSupportDiagnostic(err))
		}
		var rejected knockStatusError
		if errors.As(err, &rejected) {
			appError(w, int(rejected), "support_request_rejected")
			return
		}
		appError(w, http.StatusServiceUnavailable, "support_service_unavailable")
		return
	}
	if endID != "" {
		slog.Info("Knock support end confirmed", "source", "vos_admin", "session_id", endID)
	}
	a.recordHistory(response.Bytes(), path == "")
	_, _ = response.WriteTo(w)
}

func (a *knockApp) relaySettings(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		_, custom, err := knockRelayFile()
		if err != nil {
			appError(w, 500, "relay_status_unavailable")
			return
		}
		mode := "default"
		if custom {
			mode = "custom"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"mode": mode})
	case http.MethodPost:
		path, err := overridePath()
		if err != nil || setRelayOverride(r.Body, path) != nil {
			appError(w, 400, "invalid_relay_settings")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		path, err := overridePath()
		if err == nil {
			err = os.Remove(path)
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			appError(w, 500, "relay_reset_failed")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		appError(w, 405, "method_not_allowed")
	}
}

func appError(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code})
}
