package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/rivergate-dev/rivergate-anubis-csi-provider/internal/csiprovider"
	"google.golang.org/grpc"
	providerapi "sigs.k8s.io/secrets-store-csi-driver/provider/v1alpha1"
)

const providerVersion = "0.1.0"

func main() {
	if err := run(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "rivergate-anubis-csi-provider: startup or server failure")
		os.Exit(1)
	}
}

func run() error {
	socketPath := os.Getenv("CSI_PROVIDER_SOCKET")
	providerName := os.Getenv("CSI_PROVIDER_NAME")
	serverURL := os.Getenv("RIVERGATE_SERVER_URL")
	audience := os.Getenv("RIVERGATE_WORKLOAD_AUDIENCE")
	healthAddress := os.Getenv("HEALTH_ADDRESS")
	if socketPath == "" || providerName == "" || serverURL == "" || !validRivergateOrigin(serverURL) || audience == "" || healthAddress == "" {
		return errors.New("CSI_PROVIDER_SOCKET, CSI_PROVIDER_NAME, valid RIVERGATE_SERVER_URL, RIVERGATE_WORKLOAD_AUDIENCE, and HEALTH_ADDRESS are required")
	}
	if len(socketPath) > 100 || !filepath.IsAbs(socketPath) {
		return errors.New("CSI provider socket path is invalid")
	}
	if filepath.Base(socketPath) != providerName+".sock" {
		return errors.New("CSI provider socket filename does not match its registered name")
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0750); err != nil {
		return errors.New("create CSI provider socket directory")
	}
	if info, err := os.Lstat(socketPath); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return errors.New("CSI provider socket path already exists and is not a socket")
		}
		if err := os.Remove(socketPath); err != nil {
			return errors.New("remove stale CSI provider socket")
		}
	} else if !os.IsNotExist(err) {
		return errors.New("inspect CSI provider socket path")
	}
	listener, err := net.Listen("unix", socketPath)
	if err != nil {
		return errors.New("listen on CSI provider socket")
	}
	defer func() {
		_ = listener.Close()
		_ = os.Remove(socketPath)
	}()
	if err := os.Chmod(socketPath, 0660); err != nil {
		return errors.New("set CSI provider socket permissions")
	}

	httpClient := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	provider, err := csiprovider.New(csiprovider.Config{
		ServerURL:  serverURL,
		Audience:   audience,
		Name:       providerName,
		Version:    providerVersion,
		HTTPClient: httpClient,
	})
	if err != nil {
		return errors.New("configure CSI provider")
	}
	grpcServer := grpc.NewServer(grpc.MaxRecvMsgSize(4<<20), grpc.MaxSendMsgSize(4<<20))
	providerapi.RegisterCSIDriverProviderServer(grpcServer, provider)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	healthServer := &http.Server{Addr: healthAddress, Handler: mux, ReadHeaderTimeout: 3 * time.Second}
	serveResult := make(chan error, 2)
	go func() {
		if err := grpcServer.Serve(listener); err != nil {
			serveResult <- err
		}
	}()
	go func() {
		if err := healthServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveResult <- err
		}
	}()
	signalContext, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	select {
	case <-serveResult:
		grpcServer.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = healthServer.Shutdown(ctx)
		return errors.New("serve CSI provider requests")
	case <-signalContext.Done():
		grpcServer.GracefulStop()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = healthServer.Shutdown(ctx)
	}
	return nil
}

func validRivergateOrigin(serverURL string) bool {
	parsed, err := url.Parse(serverURL)
	if err != nil || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" ||
		(parsed.Path != "" && parsed.Path != "/") {
		return false
	}
	return parsed.Scheme == "https" || (parsed.Scheme == "http" &&
		(parsed.Hostname() == "localhost" || parsed.Hostname() == "127.0.0.1" || parsed.Hostname() == "::1"))
}
