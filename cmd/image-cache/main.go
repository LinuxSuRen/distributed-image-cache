package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/linuxsuren/distributed-image-cache/internal/cluster"
	"github.com/linuxsuren/distributed-image-cache/internal/config"
	"github.com/linuxsuren/distributed-image-cache/internal/dockerdaemon"
	"github.com/linuxsuren/distributed-image-cache/internal/logging"
	"github.com/linuxsuren/distributed-image-cache/internal/p2p"
	"github.com/linuxsuren/distributed-image-cache/internal/registry"
	"github.com/linuxsuren/distributed-image-cache/internal/store"
)

//go:embed web/*
var uiFiles embed.FS

var version = "dev"
var buildCommit = "unknown"
var buildDate = "unknown"

func printVersion() {
	fmt.Printf("%s (%s, %s)\n", version, buildCommit, buildDate)
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			printVersion()
			return
		case "docker":
			if err := runDockerCommand(os.Args[2:]); err != nil {
				log.Print(err)
				os.Exit(2)
			}
			return
		case "docker-mirror":
			if err := runDockerCommand(append([]string{"configure"}, os.Args[2:]...)); err != nil {
				log.Print(err)
				os.Exit(2)
			}
			return
		case "cache":
			if err := runCacheCommand(os.Args[2:], os.Stdout, http.DefaultClient); err != nil {
				log.Print(err)
				os.Exit(2)
			}
			return
		}
	}
	versionFlag := flag.Bool("version", false, "print version")
	configPath := flag.String("config", config.DefaultPath, "path to configuration (embedded default is used when this file is absent)")
	flag.Parse()
	if *versionFlag {
		printVersion()
		return
	}
	cfg, err := config.LoadWithDefault(*configPath)
	if err != nil {
		log.Fatal(err)
	}
	logger, err := logging.New(cfg.EffectiveLogLevel())
	if err != nil {
		log.Fatal(err)
	}
	slog.SetDefault(logger)
	if err := run(cfg); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("image-cache service stopped with error", "error", err)
		os.Exit(1)
	}
}

func runDockerCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: image-cache docker configure [--daemon-config PATH] [--mirror URL] [--restart]")
	}
	switch args[0] {
	case "configure", "configure-mirror", "mirror":
		return configureDockerMirror(args[1:])
	case "probe":
		return probeDockerMirror(args[1:])
	default:
		return fmt.Errorf("unknown docker subcommand %q, use configure", args[0])
	}
}

func newDockerDaemonFlagSet(name string) (*flag.FlagSet, *string, error) {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	defaultPath, err := dockerdaemon.DefaultConfigPath(runtime.GOOS)
	if err != nil {
		return nil, nil, err
	}
	path := flags.String("daemon-config", defaultPath, "Docker daemon JSON path")
	flags.StringVar(path, "config", defaultPath, "alias for --daemon-config")
	return flags, path, nil
}

func probeDockerMirror(args []string) error {
	flags, path, err := newDockerDaemonFlagSet("image-cache docker probe")
	if err != nil {
		return err
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	result, err := dockerdaemon.Probe(*path, runtime.GOOS, nil)
	if err != nil {
		return err
	}
	fmt.Printf("Docker mirror config: %s\n", result.Path)
	if result.Mirror == "" {
		fmt.Println("registry mirror: not configured")
	} else {
		fmt.Printf("registry mirror: %s\nhealth endpoint: %s\n", result.Mirror, result.HealthURL)
		if result.Skipped {
			fmt.Println("reachable: skipped (Docker Desktop VM network)")
		} else {
			fmt.Printf("reachable: %t\n", result.Reachable)
		}
	}
	if result.Warning != "" {
		fmt.Printf("warning: %s\n", result.Warning)
	}
	if result.Verification != "" {
		fmt.Printf("verification: %s\n", result.Verification)
	}
	if result.Error != "" {
		fmt.Printf("error: %s\n", result.Error)
	}
	return nil
}

func configureDockerMirror(args []string) error {
	flags, path, err := newDockerDaemonFlagSet("image-cache docker configure")
	if err != nil {
		return err
	}
	mirror := flags.String("mirror", dockerdaemon.DefaultMirror, "registry mirror URL")
	restart := flags.Bool("restart", false, "restart Docker using the platform-native manager after updating the configuration")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	result, err := dockerdaemon.ConfigureMirror(*path, *mirror)
	if err != nil {
		return err
	}
	if result.Changed {
		fmt.Printf("Docker daemon config updated: %s\nregistry mirror: %s\n", result.Path, result.Mirror)
	} else {
		fmt.Printf("Docker daemon config already contains mirror: %s\n", result.Mirror)
	}
	if *restart {
		if err := dockerdaemon.Restart(); err != nil {
			return err
		}
		fmt.Println("Docker daemon restarted")
	}
	return nil
}

type cacheCLIResponse struct {
	Data  cacheCLIData      `json:"data"`
	Error cacheCLIErrorBody `json:"error"`
}

type cacheCLIData struct {
	Items []cacheBlobResponse `json:"items"`
	Count int                 `json:"count"`
}

type cacheCLIErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type cacheCLI struct {
	Endpoint   string
	AdminToken string
	Output     io.Writer
	Client     *http.Client
}

func runCacheCommand(args []string, output io.Writer, client *http.Client) error {
	if len(args) == 0 {
		return errors.New("usage: image-cache cache <list|delete> [flags]")
	}
	if client == nil {
		client = http.DefaultClient
	}
	cli := cacheCLI{Endpoint: "http://127.0.0.1:5000", AdminToken: os.Getenv("IMAGE_CACHE_ADMIN_TOKEN"), Output: output, Client: client}
	switch args[0] {
	case "list":
		return cli.list(args[1:])
	case "delete":
		return cli.delete(args[1:])
	default:
		return fmt.Errorf("unknown cache subcommand %q, use list or delete", args[0])
	}
}

func (c cacheCLI) list(args []string) error {
	flags := flag.NewFlagSet("image-cache cache list", flag.ContinueOnError)
	flags.SetOutput(c.Output)
	endpoint := flags.String("endpoint", c.Endpoint, "cache service URL")
	limit := flags.Int("limit", 20, "maximum number of cached blobs to show")
	jsonOutput := flags.Bool("json", false, "print JSON data")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("invalid cache list options: %w", err)
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	if *limit < 1 || *limit > 200 {
		return errors.New("cache list limit must be between 1 and 200")
	}
	response, err := c.request(http.MethodGet, strings.TrimRight(*endpoint, "/")+"/api/cache/blobs?limit="+strconv.Itoa(*limit), "")
	if err != nil {
		return fmt.Errorf("cache list failed: %w", err)
	}
	if *jsonOutput {
		return json.NewEncoder(c.Output).Encode(response.Data)
	}
	fmt.Fprintln(c.Output, "DIGEST\tSIZE\tLAST ACCESSED")
	for _, item := range response.Data.Items {
		accessed := "-"
		if item.Accessed > 0 {
			accessed = time.Unix(0, item.Accessed).UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(c.Output, "%s\t%d\t%s\n", item.Digest, item.Size, accessed)
	}
	if len(response.Data.Items) == 0 {
		fmt.Fprintln(c.Output, "No cached blobs.")
	}
	return nil
}

func (c cacheCLI) delete(args []string) error {
	flags := flag.NewFlagSet("image-cache cache delete", flag.ContinueOnError)
	flags.SetOutput(c.Output)
	endpoint := flags.String("endpoint", c.Endpoint, "cache service URL")
	token := flags.String("admin-token", c.AdminToken, "administrator token, defaults to IMAGE_CACHE_ADMIN_TOKEN")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return fmt.Errorf("invalid cache delete options: %w", err)
	}
	if flags.NArg() != 1 {
		return errors.New("usage: image-cache cache delete [--endpoint URL] [--admin-token TOKEN] sha256:<digest>")
	}
	digest := flags.Arg(0)
	if !isSHA256Digest(digest) {
		return errors.New("cache delete requires a sha256 digest")
	}
	if *token == "" {
		return errors.New("cache delete requires an administrator token")
	}
	if _, err := c.request(http.MethodDelete, strings.TrimRight(*endpoint, "/")+"/api/cache/blobs/"+url.PathEscape(digest), *token); err != nil {
		return fmt.Errorf("cache delete failed: %w", err)
	}
	fmt.Fprintf(c.Output, "Deleted cached blob %s.\n", digest)
	return nil
}

func isSHA256Digest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

func (c cacheCLI) request(method, endpoint, token string) (cacheCLIResponse, error) {
	request, err := http.NewRequest(method, endpoint, nil)
	if err != nil {
		return cacheCLIResponse{}, errors.New("unable to contact the cache service")
	}
	request.Header.Set("Accept", "application/json")
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	response, err := c.Client.Do(request)
	if err != nil {
		return cacheCLIResponse{}, errors.New("unable to contact the cache service")
	}
	defer response.Body.Close()
	var payload cacheCLIResponse
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil && response.StatusCode != http.StatusNoContent {
		return cacheCLIResponse{}, errors.New("the cache service returned an invalid response")
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		if payload.Error.Message != "" {
			return cacheCLIResponse{}, errors.New(payload.Error.Message)
		}
		return cacheCLIResponse{}, errors.New("the cache service rejected the request")
	}
	return payload, nil
}

func run(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	blobs, err := store.NewFileStore(cfg.StoragePath)
	if err != nil {
		return err
	}
	runtimeConfig, err := newRegistryRuntime(cfg)
	if err != nil {
		return err
	}
	proxy, err := registry.NewProxyWithResolver(blobs, runtimeConfig.resolver, cfg.StoragePath+"/manifests", cfg.CacheTTL.Duration())
	if err != nil {
		return err
	}

	clusterNode, err := newClusterNode(cfg)
	if err != nil {
		return err
	}
	if clusterNode != nil {
		go func() {
			if err := clusterNode.Start(ctx); err != nil && ctx.Err() == nil {
				slog.Error("cluster broadcaster failed", "error", err)
			}
		}()
		defer clusterNode.Close()
	}

	registryHandler := logging.RequestLogger(slog.Default().With("server", "registry"), proxyHandlerWithRuntime(proxy, clusterNode, blobs, runtimeConfig, proxy, runtimeConfig))
	peerHandler := logging.RequestLogger(slog.Default().With("server", "peer"), p2p.NewServer(blobs, cfg.ClusterToken))
	proxyServer := &http.Server{Addr: cfg.Listen, Handler: registryHandler}
	peerServer := &http.Server{Addr: cfg.PeerListen, Handler: peerHandler}
	errorsCh := make(chan error, 2)
	go func() {
		slog.Info("registry proxy listening", "addr", cfg.Listen)
		errorsCh <- serveHTTP(proxyServer, cfg.TLSCert, cfg.TLSKey)
	}()
	go func() {
		slog.Info("peer cache listening", "addr", cfg.PeerListen)
		errorsCh <- serveHTTP(peerServer, cfg.TLSCert, cfg.TLSKey)
	}()
	go garbageCollector(ctx, blobs, proxy, cfg.MaxCacheBytes, cfg.GCInterval.Duration())
	if clusterNode != nil {
		go clusterNode.AutoJoin(ctx, cfg.ControlPeers)
	}

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = proxyServer.Shutdown(shutdownCtx)
		_ = peerServer.Shutdown(shutdownCtx)
		return nil
	case err := <-errorsCh:
		_ = proxyServer.Shutdown(context.Background())
		_ = peerServer.Shutdown(context.Background())
		return err
	}
}

// peerHealthRoute pairs one registry route's peer source with the identity
// reported by /api/peers. Each route owns an independent p2p.Source, so the
// same peer URL can appear once per route with route-specific statistics.
type peerHealthRoute struct {
	route    string
	upstream string
	source   *p2p.Source
}

func (r peerHealthRoute) Health(ctx context.Context) []p2p.PeerStatus {
	if r.source == nil {
		return []p2p.PeerStatus{}
	}
	statuses := r.source.Health(ctx)
	for index := range statuses {
		statuses[index].Route = r.route
		statuses[index].Upstream = r.upstream
	}
	return statuses
}

type registryRuntime struct {
	mu         sync.RWMutex
	config     *config.Manager
	resolver   *registry.Resolver
	peerRoutes []peerHealthRoute
}

func newRegistryRuntime(cfg config.Config) (*registryRuntime, error) {
	defaultRoute, routes, peerRoutes, err := buildRegistryRoutesWithCredentials(cfg)
	if err != nil {
		return nil, err
	}
	resolver, err := registry.NewResolver(defaultRoute, routes)
	if err != nil {
		return nil, err
	}
	return &registryRuntime{config: config.NewManager(cfg), resolver: resolver, peerRoutes: peerRoutes}, nil
}

func buildRegistryRoutes(cfg config.Config) (registry.Route, map[string]registry.Route, []peerHealthRoute, error) {
	upstream, err := registry.NewClient(cfg.Upstream)
	if err != nil {
		return registry.Route{}, nil, nil, err
	}
	peers := p2p.NewSourceForRegistryWithTimeout(cfg.Peers, cfg.Upstream, cfg.PeerTimeoutDuration(), cfg.ClusterToken)
	defaultRoute := registry.Route{Name: "default", Client: upstream, Source: registry.FallbackSource{First: peers, Second: registry.UpstreamSource{Client: upstream}}}
	peerRoutes := []peerHealthRoute{{route: "default", upstream: cfg.Upstream, source: peers}}
	routes := make(map[string]registry.Route, len(cfg.Upstreams))
	domains := make([]string, 0, len(cfg.Upstreams))
	for domain := range cfg.Upstreams {
		domains = append(domains, domain)
	}
	sort.Strings(domains)
	for _, domain := range domains {
		endpoint := cfg.Upstreams[domain]
		client, err := registry.NewClient(endpoint)
		if err != nil {
			return registry.Route{}, nil, nil, fmt.Errorf("configure upstream for %s: %w", domain, err)
		}
		routePeers := p2p.NewSourceForRegistryWithTimeout(cfg.Peers, endpoint, cfg.PeerTimeoutDuration(), cfg.ClusterToken)
		routes[domain] = registry.Route{Client: client, Source: registry.FallbackSource{First: routePeers, Second: registry.UpstreamSource{Client: client}}}
		peerRoutes = append(peerRoutes, peerHealthRoute{route: normalizeRouteAlias(domain), upstream: endpoint, source: routePeers})
	}
	return defaultRoute, routes, peerRoutes, nil
}

func normalizeRouteAlias(domain string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(domain), "."))
}

// buildRegistryRoutesWithCredentials wraps buildRegistryRoutes and attaches the
// credentials configured for the default upstream and each cache Host alias.
// Secret sources are resolved here, so both startup and a runtime routing
// update fail before routes are served or a configuration is persisted. This is
// kept separate from buildRegistryRoutes so routing construction stays
// independent of credential handling.
func buildRegistryRoutesWithCredentials(cfg config.Config) (registry.Route, map[string]registry.Route, []peerHealthRoute, error) {
	defaultRoute, routes, peerRoutes, err := buildRegistryRoutes(cfg)
	if err != nil {
		return registry.Route{}, nil, nil, err
	}
	credentials, err := cfg.ResolveUpstreamCredentials()
	if err != nil {
		return registry.Route{}, nil, nil, err
	}
	if credential, ok := credentials[config.NormalizeUpstreamCredentialKey("default")]; ok {
		defaultRoute.Client.SetCredentials(credential.Username, credential.Password)
	}
	for domain, route := range routes {
		if credential, ok := credentials[config.NormalizeUpstreamCredentialKey(domain)]; ok {
			route.Client.SetCredentials(credential.Username, credential.Password)
		}
	}
	return defaultRoute, routes, peerRoutes, nil
}

// routingConfigError carries the stable API response for a failed runtime
// configuration update while keeping the detailed cause for logs.
type routingConfigError struct {
	status  int
	code    string
	message string
	cause   error
}

func (e *routingConfigError) Error() string {
	if e.cause != nil {
		return e.cause.Error()
	}
	return e.message
}

func (e *routingConfigError) Unwrap() error { return e.cause }

// invalidRoutingConfig keeps user-correctable routing errors distinct from
// persistence failures so only a stable code and a readable hint reach the UI.
func invalidRoutingConfig(err error) error {
	return &routingConfigError{status: http.StatusBadRequest, code: "invalid_config", message: "配置内容无效，请检查后重试", cause: err}
}

func (r *registryRuntime) Current() config.Config { return r.config.Current() }

func (r *registryRuntime) Health(ctx context.Context) []p2p.PeerStatus {
	r.mu.RLock()
	routes := append([]peerHealthRoute(nil), r.peerRoutes...)
	r.mu.RUnlock()
	if len(routes) == 0 {
		return []p2p.PeerStatus{}
	}
	results := make([][]p2p.PeerStatus, len(routes))
	var waitGroup sync.WaitGroup
	for index, route := range routes {
		waitGroup.Add(1)
		go func(index int, route peerHealthRoute) {
			defer waitGroup.Done()
			results[index] = route.Health(ctx)
		}(index, route)
	}
	waitGroup.Wait()
	statuses := make([]p2p.PeerStatus, 0)
	for _, result := range results {
		statuses = append(statuses, result...)
	}
	sort.SliceStable(statuses, func(i, j int) bool {
		left, right := statuses[i], statuses[j]
		if left.Route != right.Route {
			if left.Route == "default" {
				return true
			}
			if right.Route == "default" {
				return false
			}
			return left.Route < right.Route
		}
		if left.URL != right.URL {
			return left.URL < right.URL
		}
		return left.Upstream < right.Upstream
	})
	return statuses
}

func (r *registryRuntime) UpdateRouting(upstream string, upstreams map[string]string) (config.Config, error) {
	next := r.Current()
	next.Upstream = strings.TrimSpace(upstream)
	next.Upstreams = config.CloneStringMap(upstreams)
	if err := next.Validate(); err != nil {
		return config.Config{}, invalidRoutingConfig(err)
	}
	defaultRoute, routes, peerRoutes, err := buildRegistryRoutesWithCredentials(next)
	if err != nil {
		return config.Config{}, invalidRoutingConfig(err)
	}
	// The resolver normalizes route aliases more strictly than YAML loading.
	// Check it before persisting so a rejected alias cannot leave a saved
	// configuration behind that the running process refuses to apply.
	if _, err := registry.NewResolver(defaultRoute, routes); err != nil {
		return config.Config{}, invalidRoutingConfig(err)
	}
	if err := config.Save(next.ConfigPath, next); err != nil {
		return config.Config{}, &routingConfigError{
			status:  http.StatusInternalServerError,
			code:    "config_save_failed",
			message: "配置保存失败，请稍后重试；若持续失败，请联系管理员检查服务的配置写入权限",
			cause:   err,
		}
	}
	if err := r.resolver.Replace(defaultRoute, routes); err != nil {
		return config.Config{}, &routingConfigError{
			status:  http.StatusInternalServerError,
			code:    "config_apply_failed",
			message: "配置已保存，但未能立即生效，请重启服务后重试",
			cause:   err,
		}
	}
	r.mu.Lock()
	r.peerRoutes = peerRoutes
	r.mu.Unlock()
	r.config.Replace(next)
	return next, nil
}

func newClusterNode(cfg config.Config) (*cluster.Node, error) {
	if cfg.NodeID == "" || cfg.ClusterID == "" || cfg.RaftBind == "" {
		return nil, nil
	}
	dataDir := cfg.RaftDataDir
	if dataDir == "" {
		dataDir = cfg.StoragePath + "/raft"
	}
	return cluster.New(cluster.Config{NodeID: cfg.NodeID, ClusterID: cfg.ClusterID, RaftBind: cfg.RaftBind, RaftAdvertise: cfg.RaftAdvertise, RaftDataDir: dataDir, BroadcastAddress: cfg.BroadcastAddress, BroadcastInterval: cfg.BroadcastInterval.Duration(), Bootstrap: cfg.Bootstrap, ClusterToken: cfg.ClusterToken, RaftTLSCert: cfg.RaftTLSCert, RaftTLSKey: cfg.RaftTLSKey, RaftTLSCA: cfg.RaftTLSCA})
}

type peerHealthProvider interface {
	Health(context.Context) []p2p.PeerStatus
}

func proxyHandler(proxy http.Handler, clusterNode *cluster.Node, blobs *store.FileStore, cfg config.Config, statsProxy *registry.Proxy, peers peerHealthProvider) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/v2/", proxy)
	mux.Handle("/v2", proxy)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("/metrics", func(w http.ResponseWriter, r *http.Request) { metricsHandler(w, r, blobs, clusterNode, statsProxy) })
	mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) {
		overviewHandler(w, r, blobs, clusterNode, cfg, statsProxy)
	})
	mux.HandleFunc("/api/cache/blobs", func(w http.ResponseWriter, r *http.Request) { cacheBlobsHandler(w, r, blobs, cfg) })
	mux.HandleFunc("/api/cache/blobs/", func(w http.ResponseWriter, r *http.Request) { cacheBlobHandler(w, r, blobs, cfg) })
	mux.HandleFunc("/api/nodes", func(w http.ResponseWriter, r *http.Request) { nodesHandler(w, r, clusterNode, cfg) })
	mux.HandleFunc("/api/peers", func(w http.ResponseWriter, r *http.Request) { peersHandler(w, r, peers) })
	ui, err := fs.Sub(uiFiles, "web")
	if err == nil {
		mux.Handle("/", http.FileServer(http.FS(ui)))
	}
	if clusterNode != nil {
		mux.HandleFunc("/cluster/v1/join", clusterNode.JoinHandler)
		mux.HandleFunc("/cluster/status", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, clusterNode.Status()) })
	}
	return mux
}

func proxyHandlerWithRuntime(proxy http.Handler, clusterNode *cluster.Node, blobs *store.FileStore, runtime *registryRuntime, statsProxy *registry.Proxy, peers peerHealthProvider) http.Handler {
	base := proxyHandler(proxy, clusterNode, blobs, runtime.Current(), statsProxy, peers)
	mux := http.NewServeMux()
	mux.HandleFunc("/api/overview", func(w http.ResponseWriter, r *http.Request) {
		overviewHandler(w, r, blobs, clusterNode, runtime.Current(), statsProxy)
	})
	mux.HandleFunc("/api/config", func(w http.ResponseWriter, r *http.Request) { routingConfigHandler(w, r, runtime) })
	mux.Handle("/", base)
	return mux
}

type routingConfigRequest struct {
	Upstream  string            `json:"upstream"`
	Upstreams map[string]string `json:"upstreams"`
}

func routingConfigHandler(w http.ResponseWriter, r *http.Request, runtime *registryRuntime) {
	cfg := runtime.Current()
	if r.Method == http.MethodGet {
		writeAPIData(w, map[string]any{"upstream": cfg.Upstream, "upstreams": cfg.Upstreams, "admin_operations_enabled": cfg.EnableAdminOps})
		return
	}
	if r.Method != http.MethodPut {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持查询或更新上游配置")
		return
	}
	if !cfg.EnableAdminOps || !validAdminRequest(r, cfg.AdminToken) {
		writeAPIError(w, http.StatusForbidden, "admin_required", "修改配置需要管理员令牌")
		return
	}
	var request routingConfigRequest
	decoder := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_config", "配置格式无效")
		return
	}
	updated, err := runtime.UpdateRouting(request.Upstream, request.Upstreams)
	if err != nil {
		var updateErr *routingConfigError
		if errors.As(err, &updateErr) {
			slog.ErrorContext(r.Context(), "update routing config failed", "code", updateErr.code, "error", updateErr.cause)
			writeAPIError(w, updateErr.status, updateErr.code, updateErr.message)
			return
		}
		slog.ErrorContext(r.Context(), "update routing config failed", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "config_update_failed", "配置更新失败，请稍后重试或联系管理员")
		return
	}
	writeAPIData(w, map[string]any{"upstream": updated.Upstream, "upstreams": updated.Upstreams, "admin_operations_enabled": updated.EnableAdminOps})
}

type overviewResponse struct {
	NodeID      string            `json:"node_id"`
	ClusterID   string            `json:"cluster_id"`
	State       string            `json:"state"`
	Leader      string            `json:"leader"`
	Upstream    string            `json:"upstream"`
	Upstreams   map[string]string `json:"upstreams,omitempty"`
	StoragePath string            `json:"storage_path"`
	Cache       cacheOverview     `json:"cache"`
}

type cacheOverview struct {
	Bytes         int64   `json:"bytes"`
	BlobCount     int     `json:"blob_count"`
	ManifestBytes int64   `json:"manifest_bytes"`
	ManifestCount int     `json:"manifest_count"`
	MaxBytes      int64   `json:"max_bytes"`
	Hits          uint64  `json:"hits"`
	Misses        uint64  `json:"misses"`
	HitRate       float64 `json:"hit_rate"`
}

func nodesHandler(w http.ResponseWriter, r *http.Request, clusterNode *cluster.Node, cfg config.Config) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持查询节点")
		return
	}
	if clusterNode == nil {
		writeAPIData(w, map[string]any{"items": []any{map[string]any{"id": cfg.NodeID, "address": "", "voter": true, "local": true}}, "count": 1})
		return
	}
	members, err := clusterNode.Members()
	if err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "cluster_members_unavailable", "读取集群节点失败")
		return
	}
	items := make([]map[string]any, 0, len(members))
	for _, member := range members {
		items = append(items, map[string]any{"id": member.ID, "address": member.Address, "voter": member.Voter, "local": member.ID == cfg.NodeID, "leader": member.Address == clusterNode.Leader()})
	}
	writeAPIData(w, map[string]any{"items": items, "count": len(items)})
}

func peersHandler(w http.ResponseWriter, r *http.Request, peers peerHealthProvider) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持查询 peer 状态")
		return
	}
	writeAPIData(w, map[string]any{"items": peers.Health(r.Context())})
}

func metricsHandler(w http.ResponseWriter, r *http.Request, blobs *store.FileStore, clusterNode *cluster.Node, proxy *registry.Proxy) {
	entries, err := blobs.List(r.Context())
	if err != nil {
		http.Error(w, "cache metrics unavailable", http.StatusInternalServerError)
		return
	}
	var blobBytes int64
	for _, entry := range entries {
		blobBytes += entry.Size
	}
	state := "standalone"
	if clusterNode != nil {
		state = strings.ToLower(clusterNode.State())
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	stats := registry.BlobStats{}
	manifestStats := registry.ManifestStats{}
	if proxy != nil {
		stats = proxy.Stats()
		manifestStats, err = proxy.ManifestStats()
		if err != nil {
			http.Error(w, "cache metrics unavailable", http.StatusInternalServerError)
			return
		}
	}
	_, _ = fmt.Fprintf(w, "image_cache_up 1\nimage_cache_blob_count %d\nimage_cache_manifest_count %d\nimage_cache_bytes %d\nimage_cache_blob_bytes %d\nimage_cache_manifest_bytes %d\nimage_cache_blob_hits_total %d\nimage_cache_blob_misses_total %d\nimage_cache_blob_hit_ratio %f\nimage_cache_raft_state{state=%q} 1\n", len(entries), manifestStats.Count, blobBytes+manifestStats.Bytes, blobBytes, manifestStats.Bytes, stats.Hits, stats.Misses, stats.HitRate, state)
}

type cacheBlobResponse struct {
	Digest   string `json:"digest"`
	Size     int64  `json:"size"`
	Accessed int64  `json:"accessed"`
}

func cacheBlobsHandler(w http.ResponseWriter, r *http.Request, blobs *store.FileStore, _ config.Config) {
	if r.Method != http.MethodGet {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持查询缓存条目")
		return
	}
	limit := 50
	if value, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && value > 0 {
		limit = value
	}
	if limit > 200 {
		limit = 200
	}
	entries, err := blobs.List(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "cache_list_failed", "读取缓存条目失败")
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Accessed > entries[j].Accessed })
	if len(entries) > limit {
		entries = entries[:limit]
	}
	result := make([]cacheBlobResponse, 0, len(entries))
	for _, entry := range entries {
		result = append(result, cacheBlobResponse{Digest: entry.Digest, Size: entry.Size, Accessed: entry.Accessed})
	}
	writeAPIData(w, map[string]any{"items": result, "count": len(result)})
}

func cacheBlobHandler(w http.ResponseWriter, r *http.Request, blobs *store.FileStore, cfg config.Config) {
	if r.Method != http.MethodDelete {
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "只支持删除缓存条目")
		return
	}
	if !cfg.EnableAdminOps || !validAdminRequest(r, cfg.AdminToken) {
		writeAPIError(w, http.StatusForbidden, "admin_required", "缓存删除需要管理员令牌")
		return
	}
	digest := strings.TrimPrefix(r.URL.Path, "/api/cache/blobs/")
	if digest == "" {
		writeAPIError(w, http.StatusBadRequest, "digest_required", "缺少 blob digest")
		return
	}
	if err := blobs.Remove(r.Context(), digest); err != nil {
		writeAPIError(w, http.StatusBadRequest, "cache_delete_failed", "删除缓存条目失败")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func validAdminRequest(r *http.Request, expected string) bool {
	if expected == "" {
		return false
	}
	provided := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(provided, "Bearer ") {
		provided = strings.TrimSpace(strings.TrimPrefix(provided, "Bearer "))
	}
	if provided == "" {
		provided = strings.TrimSpace(r.Header.Get("X-Admin-Token"))
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func overviewHandler(w http.ResponseWriter, r *http.Request, blobs *store.FileStore, clusterNode *cluster.Node, cfg config.Config, proxy *registry.Proxy) {
	entries, err := blobs.List(r.Context())
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "cache_list_failed", "读取缓存状态失败")
		return
	}
	var blobBytes int64
	for _, entry := range entries {
		blobBytes += entry.Size
	}
	stats := registry.BlobStats{}
	manifestStats := registry.ManifestStats{}
	if proxy != nil {
		stats = proxy.Stats()
		var err error
		manifestStats, err = proxy.ManifestStats()
		if err != nil {
			writeAPIError(w, http.StatusInternalServerError, "cache_list_failed", "读取缓存状态失败")
			return
		}
	}
	response := overviewResponse{NodeID: cfg.NodeID, ClusterID: cfg.ClusterID, State: "Standalone", Upstream: cfg.Upstream, Upstreams: cfg.Upstreams, StoragePath: cfg.StoragePath, Cache: cacheOverview{Bytes: blobBytes + manifestStats.Bytes, BlobCount: len(entries), ManifestBytes: manifestStats.Bytes, ManifestCount: manifestStats.Count, MaxBytes: cfg.MaxCacheBytes, Hits: stats.Hits, Misses: stats.Misses, HitRate: stats.HitRate}}
	if clusterNode != nil {
		response.State = clusterNode.State()
		response.Leader = clusterNode.Leader()
	}
	writeAPIData(w, response)
}

func writeAPIData(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": value})
}
func writeAPIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func garbageCollector(ctx context.Context, blobs *store.FileStore, proxy *registry.Proxy, maxBytes int64, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := collect(ctx, blobs, proxy, maxBytes, time.Now()); err != nil {
				slog.Error("cache garbage collection failed", "error", err)
			}
		}
	}
}

type cacheCandidate struct {
	size      int64
	updatedAt int64
	blob      string
	manifest  string
}

// collect removes expired manifests first, then evicts the oldest blob and
// manifest files until the combined cache fits maxBytes. Blob timestamps come
// from their last access (file modification time), while manifest timestamps
// come from the newest .body/.meta file.
func collect(ctx context.Context, blobs *store.FileStore, proxy *registry.Proxy, maxBytes int64, now time.Time) error {
	if proxy != nil {
		if err := proxy.CleanupExpiredManifests(now); err != nil {
			return fmt.Errorf("clean manifest cache: %w", err)
		}
	}
	entries, err := blobs.List(ctx)
	if err != nil {
		return err
	}
	candidates := make([]cacheCandidate, 0, len(entries))
	var total int64
	for _, entry := range entries {
		candidates = append(candidates, cacheCandidate{size: entry.Size, updatedAt: entry.Accessed, blob: entry.Digest})
		total += entry.Size
	}
	if proxy != nil {
		manifests, err := proxy.ManifestEntries()
		if err != nil {
			return fmt.Errorf("list manifest cache: %w", err)
		}
		for _, entry := range manifests {
			candidates = append(candidates, cacheCandidate{size: entry.Size, updatedAt: entry.UpdatedAt.UnixNano(), manifest: entry.Key})
			total += entry.Size
		}
	}
	if total <= maxBytes {
		return nil
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if candidates[i].updatedAt == candidates[j].updatedAt {
			return candidates[i].manifest < candidates[j].manifest
		}
		return candidates[i].updatedAt < candidates[j].updatedAt
	})
	for _, candidate := range candidates {
		if total <= maxBytes {
			break
		}
		if candidate.manifest != "" {
			if err := proxy.RemoveManifest(candidate.manifest); err != nil {
				return fmt.Errorf("evict manifest cache: %w", err)
			}
		} else if err := blobs.Remove(ctx, candidate.blob); err != nil {
			return err
		}
		total -= candidate.size
	}
	return nil
}

func serveHTTP(server *http.Server, cert, key string) error {
	if cert != "" && key != "" {
		return server.ListenAndServeTLS(cert, key)
	}
	return server.ListenAndServe()
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
