package fanout

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/fedor-git/wg-portal-2/internal/app/wireguard"
	cfgpkg "github.com/fedor-git/wg-portal-2/internal/config"
)

type EventBus interface {
	Subscribe(topic string, fn interface{}) error
}

const (
	hdrOrigin = "X-WGP-Origin"
	hdrNoEcho = "X-WGP-NoEcho"
	hdrCorrID = "X-WGP-Correlation-ID"
)

type settings struct {
	Enabled           bool
	Peers             []string
	AuthHeader        string
	AuthValue         string
	Timeout           time.Duration
	Debounce          time.Duration
	SelfURL           string
	Origin            string
	KickOnStart       bool
	Topics            []string
	TLSSkipVerify     bool
	TLSClientCertFile string
	TLSClientKeyFile  string
	TLSCACertFile     string
}

type MetricsServerHealthUpdater interface {
	SetSyncStatus(ok bool, errMsg string)
}

func Start(ctx context.Context, bus EventBus, fc cfgpkg.FanoutConfig, wireGuardManager *wireguard.Manager, collector *wireguard.StatisticsCollector, metricsServer MetricsServerHealthUpdater) {
	s := settings{
		Enabled:           fc.Enabled,
		Peers:             append([]string(nil), fc.Peers...),
		AuthHeader:        fc.AuthHeader,
		AuthValue:         fc.AuthValue,
		Timeout:           fc.Timeout,
		Debounce:          fc.Debounce,
		SelfURL:           fc.SelfURL,
		Origin:            fc.Origin,
		KickOnStart:       fc.KickOnStart,
		Topics:            append([]string(nil), fc.Topics...),
		TLSSkipVerify:     fc.TLSSkipVerify,
		TLSClientCertFile: fc.TLSClientCertFile,
		TLSClientKeyFile:  fc.TLSClientKeyFile,
		TLSCACertFile:     fc.TLSCACertFile,
	}

	if !s.Enabled {
		slog.Info("[FANOUT] disabled, skip init")
		return
	}
	if s.Timeout <= 0 {
		// 60 second timeout for sync endpoint to accommodate large peer counts
		// (241 peers with database updates + potential retries can exceed 5 seconds)
		s.Timeout = 60 * time.Second
	}
	if s.Debounce <= 0 {
		// 1 second debounce for interface topology events only
		// Peer sync events bypass debounce entirely and are sent immediately
		s.Debounce = 1 * time.Second
	}

	if s.Origin == "" {
		if host := getHost(s.SelfURL); host != "" {
			if hn, _ := net.LookupAddr(host); len(hn) > 0 {
				s.Origin = strings.TrimSuffix(hn[0], ".")
			}
			if s.Origin == "" {
				s.Origin = host
			}
		}
		if s.Origin == "" {
			s.Origin = "unknown-node"
		}
	}

	if len(s.Topics) == 0 {
		// CRITICAL: Only peer-related events trigger cross-node sync
		// Interface events (config persistence, topology) should NOT trigger fanout
		// Reason: In event-driven architecture with shared database, peers are the source of truth
		// Interface settings are local configuration and don't need cluster-wide sync
		// Peer changes are published immediately via peer:*:sync topics
		s.Topics = []string{
			"peer:created:sync", "peer:updated:sync", "peer:deleted:sync",
		}
	} else {
		// Migrate old topic names to new event-driven sync names
		// Old: peer:created → New: peer:created:sync (for immediate sync)
		// This allows users to keep existing YAML configs while using new architecture
		newTopics := []string{}
		seenTopics := make(map[string]bool) // Deduplicate topics
		syncsToAdd := map[string]bool{
			"peer:created:sync": true,
			"peer:updated:sync": true,
			"peer:deleted:sync": true,
		}

		for _, topic := range s.Topics {
			switch topic {
			case "peer:created":
				if !seenTopics["peer:created:sync"] {
					newTopics = append(newTopics, "peer:created:sync")
					seenTopics["peer:created:sync"] = true
				}
				syncsToAdd["peer:created:sync"] = false
				slog.Info("[FANOUT] migrating topic from peer:created to peer:created:sync")
			case "peer:updated":
				if !seenTopics["peer:updated:sync"] {
					newTopics = append(newTopics, "peer:updated:sync")
					seenTopics["peer:updated:sync"] = true
				}
				syncsToAdd["peer:updated:sync"] = false
				slog.Info("[FANOUT] migrating topic from peer:updated to peer:updated:sync")
			case "peer:deleted":
				if !seenTopics["peer:deleted:sync"] {
					newTopics = append(newTopics, "peer:deleted:sync")
					seenTopics["peer:deleted:sync"] = true
				}
				syncsToAdd["peer:deleted:sync"] = false
				slog.Info("[FANOUT] migrating topic from peer:deleted to peer:deleted:sync")
			case "interface:created", "interface:updated", "interface:deleted":
				// Skip interface events: they should NOT trigger fanout syncs
				// Interface config changes don't affect peer state across cluster
				slog.Warn("[FANOUT] ignoring interface topic (not needed for event-driven sync)", "topic", topic)
			default:
				// Keep any other topics as-is, but deduplicate
				if !seenTopics[topic] {
					newTopics = append(newTopics, topic)
					seenTopics[topic] = true
				}
			}
		}

		// Ensure peer:*:sync topics are always subscribed to (even if not in config)
		for syncTopic, shouldAdd := range syncsToAdd {
			if shouldAdd && !seenTopics[syncTopic] {
				newTopics = append(newTopics, syncTopic)
				seenTopics[syncTopic] = true
				slog.Info("[FANOUT] auto-adding missing peer sync topic", "topic", syncTopic)
			}
		}

		// NOTE: We do NOT auto-add interface events anymore
		// Reason: Interface changes (save config, topology updates) should not trigger cluster-wide syncs
		// Only peer changes matter for cluster sync; interface config is local state stored in database

		s.Topics = newTopics
	}

	client, err := createHTTPClient(s)
	if err != nil {
		// Fail closed: no fan-out at all rather than fan-out with weaker TLS.
		slog.Error("[FANOUT] invalid TLS configuration, fan-out disabled", "err", err)
		if metricsServer != nil {
			metricsServer.SetSyncStatus(false, "fanout disabled: "+err.Error())
		}
		return
	}
	if s.TLSSkipVerify {
		slog.Warn("[FANOUT] tls_skip_verify is enabled: peer certificates are NOT verified " +
			"and the auth header can be sent to any server that answers")
	}
	if s.AuthHeader != "" && s.AuthValue != "" {
		var dropped []string
		s.Peers, dropped = httpsOnlyPeers(s.Peers)
		if len(dropped) > 0 {
			slog.Error("[FANOUT] auth header is configured, skipping peers without https URL", "peers", dropped)
		}
	}

	f := &fanout{
		cfg:           s,
		client:        client,
		debounce:      newDebouncer(s.Debounce),
		metricsServer: metricsServer,
		wgm:           wireGuardManager,
		failedHosts:   make(map[string]*hostRetryState),
	}
	if bus != nil {
		for _, topic := range s.Topics {
			// Create closure with proper variable capture
			func(t string) {
				if err := bus.Subscribe(t, func(arg any) {
					// Peer sync events bypass debounce - transmitted immediately
					isPeerEvent := t == "peer:created:sync" || t == "peer:updated:sync" || t == "peer:deleted:sync"

					if isPeerEvent {
						// Immediate fire for peer events (no debounce delay)
						slog.Debug("[FANOUT] immediate fire for peer event", "topic", t, "arg", arg)
						go f.fireForPeerEvent(context.Background(), t, arg)
					} else {
						// Debounced fire for interface events
						// BUT: Block fanout bumps during startup to prevent cascade when peers not yet loaded
						if wireGuardManager.IsStartupComplete() {
							slog.Debug("[FANOUT] bump", "reason", "bus:"+t, "arg", arg)
							f.bump("bus:" + t)
						} else {
							slog.Debug("[FANOUT] skip bump during startup", "reason", "bus:"+t)
						}
					}
				}); err != nil {
					slog.Warn("[FANOUT] subscribe failed", "topic", t, "err", err)
				} else {
					slog.Debug("[FANOUT] subscribed", "topic", t)
				}
			}(topic)
		}
	} else {
		slog.Debug("[FANOUT] no bus provided, event-driven bumps disabled")
	}

	go f.loop(ctx)

	// REMOVED: KickOnStart full sync is NOT needed in event-driven architecture
	// Reason: Each node loads peers from shared database independently on startup
	// Full syncs waste bandwidth, trigger cascades, and 502 errors
	// Peer changes are handled efficiently via peer:*:sync events
	slog.Info("[FANOUT] starting in event-driven mode (no KickOnStart full sync)")

	authConfigured := s.AuthHeader != "" && s.AuthValue != ""
	slog.Info("[FANOUT] initialized",
		"peers", len(s.Peers),
		"topics", s.Topics,
		"self", s.SelfURL,
		"origin", s.Origin,
		"debounce", s.Debounce.String(),
		"timeout", s.Timeout.String(),
		"auth_configured", authConfigured,
	)
}

// createHTTPClient builds the client that carries the cluster auth header to the
// other portals. It fails closed: a configured CA or client certificate that
// cannot be loaded is an error, never a silent fallback to weaker settings.
func createHTTPClient(s settings) (*http.Client, error) {
	tlsConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		// Explicit opt-out only; Start logs a warning whenever it is enabled.
		InsecureSkipVerify: s.TLSSkipVerify, //nolint:gosec
	}

	if s.TLSCACertFile != "" {
		caCert, err := os.ReadFile(s.TLSCACertFile)
		if err != nil {
			return nil, fmt.Errorf("read tls_ca_cert_file %q: %w", s.TLSCACertFile, err)
		}
		caCertPool := x509.NewCertPool()
		if !caCertPool.AppendCertsFromPEM(caCert) {
			return nil, fmt.Errorf("tls_ca_cert_file %q contains no PEM certificate", s.TLSCACertFile)
		}
		// Only the pinned CA is trusted, the system roots are not consulted.
		tlsConfig.RootCAs = caCertPool
		slog.Info("[FANOUT] peer certificates are verified against the pinned CA", "file", s.TLSCACertFile)
	}

	if s.TLSClientCertFile != "" || s.TLSClientKeyFile != "" {
		if s.TLSClientCertFile == "" || s.TLSClientKeyFile == "" {
			return nil, fmt.Errorf("tls_client_cert_file and tls_client_key_file must be set together")
		}
		cert, err := tls.LoadX509KeyPair(s.TLSClientCertFile, s.TLSClientKeyFile)
		if err != nil {
			return nil, fmt.Errorf("load client certificate %q / %q: %w", s.TLSClientCertFile, s.TLSClientKeyFile, err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
		slog.Debug("[FANOUT] loaded client certificate",
			"cert", s.TLSClientCertFile, "key", s.TLSClientKeyFile)
	}

	return &http.Client{
		Timeout:   s.Timeout,
		Transport: &http.Transport{TLSClientConfig: tlsConfig},
		// Never follow redirects: a redirect could move the auth header to
		// another scheme or host. A 3xx is returned and counted as a failure.
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}, nil
}

// httpsOnlyPeers splits peer base URLs into https ones and the rest. The auth
// header must never travel over plain HTTP.
func httpsOnlyPeers(peers []string) (kept, dropped []string) {
	for _, p := range peers {
		u, err := url.Parse(strings.TrimSpace(p))
		if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
			dropped = append(dropped, p)
			continue
		}
		kept = append(kept, p)
	}
	return kept, dropped
}

type hostRetryState struct {
	lastFailureTime time.Time
	retryCount      int
}

type fanout struct {
	cfg             settings
	client          *http.Client
	debounce        *debouncer
	metricsServer   MetricsServerHealthUpdater
	wgm             *wireguard.Manager
	failedHosts     map[string]*hostRetryState
	failedHostsMu   sync.RWMutex
}

func (f *fanout) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-f.debounce.C:
			f.fire(ctx)
		}
	}
}

func (f *fanout) bump(reason string) {
	slog.Debug("[FANOUT] bump", "reason", reason)
	f.debounce.Bump()
}

// hostCanRetry checks if a host should be retried based on exponential backoff
// Retry delays: 1s, 2s, 4s for attempts 1, 2, 3 respectively
func (f *fanout) hostCanRetry(hostURL string, retryCount int) bool {
	f.failedHostsMu.RLock()
	state, exists := f.failedHosts[hostURL]
	f.failedHostsMu.RUnlock()

	if !exists {
		return true // Host not in failed cache, can retry
	}

	// Max 3 retry attempts
	if retryCount >= 3 {
		return false
	}

	// Exponential backoff: 1s * 2^(retryCount-1)
	// Attempt 0: 1s, Attempt 1: 2s, Attempt 2: 4s
	backoffDuration := time.Duration(1<<uint(retryCount)) * time.Second
	canRetry := time.Since(state.lastFailureTime) >= backoffDuration

	if canRetry {
		slog.Debug("[FANOUT_PEER] host backoff expired, can retry",
			"url", hostURL, "retry_count", state.retryCount, "backoff_duration", backoffDuration)
	}

	return canRetry
}

// markHostFailed records a host failure with timestamp and retry count
func (f *fanout) markHostFailed(hostURL string) {
	f.failedHostsMu.Lock()
	defer f.failedHostsMu.Unlock()

	if state, exists := f.failedHosts[hostURL]; exists {
		state.lastFailureTime = time.Now()
		state.retryCount++
	} else {
		f.failedHosts[hostURL] = &hostRetryState{
			lastFailureTime: time.Now(),
			retryCount:      1,
		}
	}
}

// clearHostFailed removes a host from failed cache on successful sync
func (f *fanout) clearHostFailed(hostURL string) {
	f.failedHostsMu.Lock()
	delete(f.failedHosts, hostURL)
	f.failedHostsMu.Unlock()
}

// fireForPeerEvent sends peer sync events to all nodes immediately (no debounce)
// This ensures new/updated/deleted peers propagate instantly across cluster
// For deletion events, skips HTTP sync since event handler handles deletion directly
// Implements retry logic with exponential backoff for transient failures (DNS, network)
func (f *fanout) fireForPeerEvent(ctx context.Context, topic string, peerID any) {
	// CRITICAL: Block peer sync during startup to prevent 502 cascade
	// Each peer-specific sync request requires local WireGuard to have peers loaded
	// If not started yet, skip to prevent database lookups on uninitialized state
	if !f.wgm.IsStartupComplete() {
		peerIDStr := fmt.Sprintf("%v", peerID)
		slog.Info("[FANOUT_PEER] skip peer sync during startup",
			"topic", topic, "peer_id", peerIDStr)
		return
	}

	peerIDStr := fmt.Sprintf("%v", peerID)

	var wg sync.WaitGroup
	var failedPeers []string
	var failedMutex sync.Mutex

	slog.Info("[FANOUT_PEER] sending immediate peer sync event to all nodes",
		"topic", topic, "peer_id", peerIDStr)

	for _, base := range f.cfg.Peers {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		if isSelf(base, f.cfg.SelfURL) {
			continue
		}

		// Extract event type from topic: "peer:created:sync" → "created"
		eventType := "created"
		if topic == "peer:updated:sync" {
			eventType = "updated"
		} else if topic == "peer:deleted:sync" {
			eventType = "deleted"
		}

		endpoint := strings.TrimRight(base, "/") + "/api/v1/peer/sync?peer_id=" + url.QueryEscape(peerIDStr) + "&event=" + eventType

		wg.Add(1)
		go func(u string) {
			defer wg.Done()
			
			// Skip hosts that are in backoff period
			f.failedHostsMu.RLock()
			state, inFailedCache := f.failedHosts[u]
			sentryRetryCount := 0
			if inFailedCache {
				sentryRetryCount = state.retryCount
			}
			f.failedHostsMu.RUnlock()
			
			if !f.hostCanRetry(u, sentryRetryCount) {
				slog.Debug("[FANOUT_PEER] host in backoff period, skipping",
					"url", u, "peer_id", peerIDStr, "retry_count", sentryRetryCount)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u+" (backoff)")
				failedMutex.Unlock()
				return
			}

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
			if err != nil {
				slog.Warn("[FANOUT_PEER] build request failed", "url", u, "err", err)
				f.markHostFailed(u)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u)
				failedMutex.Unlock()
				return
			}

			if f.cfg.AuthHeader != "" && f.cfg.AuthValue != "" {
				req.Header.Set(f.cfg.AuthHeader, f.cfg.AuthValue)
			}

			req.Header.Set(hdrOrigin, f.cfg.Origin)
			req.Header.Set(hdrNoEcho, "1")
			req.Header.Set(hdrCorrID, uuid.NewString())

			resp, err := f.client.Do(req)
			if err != nil {
				slog.Warn("[FANOUT_PEER] sync failed", "url", u, "peer_id", peerIDStr, "err", err)
				f.markHostFailed(u)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u)
				failedMutex.Unlock()
				return
			}
			_ = resp.Body.Close()

			if resp.StatusCode >= 300 {
				slog.Warn("[FANOUT_PEER] sync non-2xx", "url", u, "peer_id", peerIDStr, "status", resp.Status)
				f.markHostFailed(u)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u+" ("+resp.Status+")")
				failedMutex.Unlock()
				return
			}
			
			// Success: clear from failed cache
			f.clearHostFailed(u)
			slog.Debug("[FANOUT_PEER] sync ok", "url", u, "peer_id", peerIDStr)
		}(endpoint)
	}

	wg.Wait()

	if len(failedPeers) > 0 {
		errMsg := fmt.Sprintf("Peer sync failed for peers: %s", strings.Join(failedPeers, ", "))
		slog.Warn("[FANOUT_PEER] some peers failed", "failed_count", len(failedPeers), "message", errMsg)
		f.metricsServer.SetSyncStatus(false, errMsg)
	} else {
		slog.Info("[FANOUT_PEER] all peers synced successfully", "peer_id", peerIDStr)
		f.metricsServer.SetSyncStatus(true, "")
	}
}

func (f *fanout) fire(ctx context.Context) {
	var wg sync.WaitGroup
	var failedPeers []string
	var failedMutex sync.Mutex

	for _, base := range f.cfg.Peers {
		base = strings.TrimSpace(base)
		if base == "" {
			continue
		}
		if isSelf(base, f.cfg.SelfURL) {
			continue
		}
		endpoint := strings.TrimRight(base, "/") + "/api/v1/peer/sync"

		wg.Add(1)
		go func(u string) {
			defer wg.Done()

			req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, nil)
			if err != nil {
				slog.Warn("[FANOUT] build request failed", "url", u, "err", err)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u)
				failedMutex.Unlock()
				return
			}

			if f.cfg.AuthHeader != "" && f.cfg.AuthValue != "" {
				req.Header.Set(f.cfg.AuthHeader, f.cfg.AuthValue)
				slog.Debug("[FANOUT] adding auth header", "header", f.cfg.AuthHeader, "url", u)
			} else {
				slog.Warn("[FANOUT] no auth configured for request", "url", u)
			}

			req.Header.Set(hdrOrigin, f.cfg.Origin)
			req.Header.Set(hdrNoEcho, "1")
			req.Header.Set(hdrCorrID, uuid.NewString())

			resp, err := f.client.Do(req)
			if err != nil {
				slog.Warn("[FANOUT] sync failed", "url", u, "err", err)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u)
				failedMutex.Unlock()
				return
			}
			_ = resp.Body.Close()

			if resp.StatusCode >= 300 {
				slog.Warn("[FANOUT] sync non-2xx", "url", u, "status", resp.Status)
				failedMutex.Lock()
				failedPeers = append(failedPeers, u+" ("+resp.Status+")")
				failedMutex.Unlock()
				return
			}
			slog.Debug("[FANOUT] sync ok", "url", u)
		}(endpoint)
	}

	wg.Wait()

	// Update health status based on sync results
	if len(failedPeers) > 0 {
		errMsg := "Sync failed for peers: " + strings.Join(failedPeers, ", ")
		f.metricsServer.SetSyncStatus(false, errMsg)
	} else {
		f.metricsServer.SetSyncStatus(true, "")
	}
}

type debouncer struct {
	d   time.Duration
	tmu sync.Mutex
	t   *time.Timer
	C   chan struct{}
}

func newDebouncer(d time.Duration) *debouncer {
	return &debouncer{
		d: d,
		C: make(chan struct{}, 1),
	}
}

func (d *debouncer) Bump() {
	d.tmu.Lock()
	defer d.tmu.Unlock()

	if d.t == nil {
		d.t = time.AfterFunc(d.d, func() {
			select {
			case d.C <- struct{}{}:
			default:
			}
			d.reset()
		})
		return
	}

	if !d.t.Stop() {
		select {
		case <-d.C:
		default:
		}
	}
	d.t.Reset(d.d)
}

func (d *debouncer) reset() {
	d.tmu.Lock()
	defer d.tmu.Unlock()
	d.t = nil
}

func isSelf(targetBase, selfBase string) bool {
	if selfBase == "" || targetBase == "" {
		return false
	}

	tu, terr := url.Parse(strings.TrimSpace(targetBase))
	su, serr := url.Parse(strings.TrimSpace(selfBase))
	if terr != nil || serr != nil {
		return strings.TrimRight(targetBase, "/") == strings.TrimRight(selfBase, "/")
	}

	ts := strings.ToLower(tu.Scheme)
	ss := strings.ToLower(su.Scheme)
	if ts == "" {
		ts = "http"
	}
	if ss == "" {
		ss = "http"
	}

	th := normalizeHostPort(tu.Host, ts)
	sh := normalizeHostPort(su.Host, ss)

	return ts == ss && th == sh
}

func normalizeHostPort(host, scheme string) string {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" {
		return ""
	}
	if !strings.Contains(h, ":") {
		switch scheme {
		case "https":
			h += ":443"
		default:
			h += ":80"
		}
	}
	return h
}

func getHost(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil {
		return ""
	}
	h := u.Host
	if i := strings.IndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	return h
}
