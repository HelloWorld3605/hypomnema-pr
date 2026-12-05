package agy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ported from 9router-go's internal/acp/agy/pool.go (MIT). The minimum version is Orca's
// (src/main/antigravity/antigravity-host-acp.ts, ANTIGRAVITY_HOST_ACP_MINIMUM_VERSION and
// isCompatibleAntigravityHostAcp).

// The warm pool's bounds: a hard total of workers and an idle time, so an account no longer used does not keep its
// agy process.
const (
	poolMaxWorkers   = 4
	poolIdleTTL      = 5 * time.Minute
	poolHandshakeTTL = 30 * time.Second
)

// MinimumVersion is the oldest agy shown to run a chat on a home it is given (--gemini-dir) (Orca, checked on 1.5.5,
// 1.5.13 and 1.5.16).
const MinimumVersion = "1.5.5"

// acpServerName is what agy calls itself in initialize's agentInfo (Orca's isCompatibleAntigravityHostAcp).
const acpServerName = "Antigravity ACP Server"

// poolEntry is one initialized agy worker and the session it serves next. sid "" means none is prepared: a turn
// with tools opens its own session on the process's --ide-mcp-port bridge. Fields are guarded by Pool.mu, except
// while the entry is leased (inUse), when the lease holder owns client, bridge and dir.
type poolEntry struct {
	key           string
	config        string // account home and binary
	client        *Client
	bridge        *MCPBridge // loopback TCP NDJSON bridge for --ide-mcp-port; nil for text-only workers
	dir           *AccountDir
	sid           string
	preparedFor   string // the model the prepared session was opened with
	model         string // the model the next refill opens a session with
	credKey       string
	toolsKey      string // canonical digest of the process's fixed MCP tools (oh-my-pi host.ts:251,255)
	gen           uint64 // bumped on lease; a refill of an older one is dropped
	lastUsed      time.Time
	inUse         bool
	acceptsImages bool // agentCapabilities.promptCapabilities.image from initialize (issue #2056)
}

// Pool keeps agy workers warm between turns. A cold turn pays spawn, initialize and session/new (1.0–1.7 s on agy
// 1.5.14, 9router-go); a warm worker with a prepared session pays only session/prompt.
//
// An account has one worker on a node (issue #1867's design, "one warm worker per account home"): its workers would
// share the home's one token file, and one that ends clears it under the other (review of PR #1889). 9router-go
// leases extra workers of one account; here a second turn of the account waits for the first (claim), as a turn
// waits for a place in the Manager, and the gateway runs the account on another node meanwhile.
type Pool struct {
	mu      sync.Mutex
	entries map[string]*poolEntry
	// homes holds a place for each account home: taken while a turn of the account runs.
	homes   map[string]chan struct{}
	nextKey int
	max     int
	ttl     time.Duration
	// command builds an agy process for an account's home; the Service's launch.
	command func(bin string, dir *AccountDir) commandSpec
	now     func() time.Time
}

// NewPool is a warm pool with 9router-go's bounds for the zero values.
func NewPool(maxWorkers int, ttl time.Duration) *Pool {
	if maxWorkers <= 0 {
		maxWorkers = poolMaxWorkers
	}

	if ttl <= 0 {
		ttl = poolIdleTTL
	}

	return &Pool{
		entries: make(map[string]*poolEntry), homes: make(map[string]chan struct{}), max: maxWorkers, ttl: ttl,
		command: launchSpec, now: time.Now,
	}
}

// claim waits until no turn of the account runs on its home, within ctx, which the Manager's Admit bounded, and holds the home until the
// returned func is called; a turn still running then is ErrBusy, which the gateway passes over for another node.
func (p *Pool) claim(ctx context.Context, root string) (func(), error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve account dir: %w", err)
	}

	p.mu.Lock()

	home, ok := p.homes[abs]
	if !ok {
		home = make(chan struct{}, 1)
		p.homes[abs] = home
	}

	p.mu.Unlock()

	select {
	case home <- struct{}{}:
		return sync.OnceFunc(func() { <-home }), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func poolConfig(root, bin string) string { return root + "\x00" + bin }

func credKey(o TurnOptions) string {
	return o.Credentials.AccessToken + "\x00" + o.Credentials.RefreshToken
}

// toolsKey digests the turn's client tools so a warm worker is reused only for the same tool set; --ide-mcp-port
// fixes a process's tool list on startup (oh-my-pi host.ts:251,255). Go's encoding/json sorts map keys.
func toolsKey(tools []MCPTool) string {
	if len(tools) == 0 {
		return ""
	}

	b, err := json.Marshal(tools)
	if err != nil {
		return ""
	}

	sum := sha256.Sum256(b)

	return hex.EncodeToString(sum[:])
}

// lease is a checked-out worker; release is called once and drops a dirty worker.
type lease struct {
	pool  *Pool
	entry *poolEntry
	sid   string // the prepared session, "" when the turn opens its own
	dirty bool   // a fault was seen: the worker is never given out again
}

// acquire returns the account's warm worker, spawning it when there is none. A worker whose credential pair changed
// is replaced: it read the old one. The account's worker in use is never doubled: the caller claims the home first.
func (p *Pool) acquire(ctx context.Context, opts TurnOptions, bin, model string) (*lease, error) {
	dir, err := NewAccountDir(opts.AccountRoot)
	if err != nil {
		return nil, err
	}

	config := poolConfig(dir.Root, bin)
	ck := credKey(opts)
	tk := toolsKey(opts.MCPTools)

	p.mu.Lock()
	p.sweepLocked()

	for _, e := range p.entries {
		if e.dir.Root == dir.Root && e.inUse {
			p.mu.Unlock()

			return nil, fmt.Errorf("%w: a turn of the account runs on this node's agy", ErrBusy)
		}
	}

	for _, e := range p.entries {
		if e.dir.Root != dir.Root {
			continue
		}

		if e.config != config || e.credKey != ck || e.toolsKey != tk || !e.alive() {
			// Another agy, a refreshed token pair, or a different tool set: the idle worker cannot serve it.
			p.removeLocked(e)

			continue
		}

		e.inUse = true
		e.gen++
		e.model = model

		sid := ""
		if len(opts.MCPTools) == 0 && e.preparedFor == model {
			sid = e.sid
		}

		e.sid, e.preparedFor = "", ""
		p.mu.Unlock()

		return &lease{pool: p, entry: e, sid: sid}, nil
	}

	if len(p.entries) >= p.max {
		p.evictOldestIdleLocked()
	}

	if len(p.entries) >= p.max {
		p.mu.Unlock()

		return nil, fmt.Errorf("%w: the warm pool is full", ErrBusy)
	}

	p.nextKey++
	e := &poolEntry{
		key: fmt.Sprintf("%s#%d", config, p.nextKey), config: config, dir: dir, credKey: ck, toolsKey: tk,
		model: model, inUse: true, lastUsed: p.now(),
	}
	p.entries[e.key] = e
	p.mu.Unlock()

	if err := p.spawn(ctx, e, opts, bin); err != nil {
		p.mu.Lock()
		delete(p.entries, e.key)
		p.mu.Unlock()

		_ = dir.Clear()

		return nil, err
	}

	return &lease{pool: p, entry: e}, nil
}

// spawn writes the credentials, starts the worker and runs initialize within the handshake's bound. The process
// belongs to the pool, not to the turn, so it is not tied to the turn's context.
func (p *Pool) spawn(ctx context.Context, e *poolEntry, opts TurnOptions, bin string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := e.dir.WriteCredentials(opts.Credentials, p.now()); err != nil {
		return err
	}

	if err := e.dir.WriteRelayAgent(); err != nil {
		return err
	}

	var (
		bridge   *MCPBridge
		port     int
		ncBinDir string
	)

	if len(opts.MCPTools) > 0 {
		// agy connects to --ide-mcp-port by spawning `nc 127.0.0.1 <port>` (oh-my-pi host.ts:877).
		// Prefer system nc (installed by firstboot on new machines); on upgraded or minimal nodes without
		// nc on PATH, fall back to an owner-only wrapper invoking `hypomnema-node agy-nc`.
		if _, err := exec.LookPath("nc"); err != nil {
			if opts.FallbackNC == "" {
				return fmt.Errorf("%w: agy needs nc (netcat) on PATH for its tool bridge: %w", ErrBinary, err)
			}

			ncBinDir, err = writeFallbackNC(e.dir.Root, opts.FallbackNC)
			if err != nil {
				return fmt.Errorf("%w: preparing fallback nc for agy tool bridge: %w", ErrBinary, err)
			}
		}

		var err error

		bridge, err = StartMCPBridge(context.WithoutCancel(ctx), opts.MCPTools)
		if err != nil {
			return err
		}

		port = bridge.Port()
	}

	hctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), poolHandshakeTTL)
	defer cancel()

	client, err := Start(p.command(bin, e.dir).acp(port, ncBinDir))
	if err != nil {
		_ = bridge.Close()

		return fmt.Errorf("%w: %w", ErrBinary, err)
	}

	if err := ctx.Err(); err != nil {
		client.Close()
		_ = bridge.Close()

		return err
	}

	res, err := client.Call(hctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientInfo":         map[string]any{"name": "hypomnema", "version": "1.0"},
		"clientCapabilities": map[string]any{},
	})
	if err != nil {
		client.Close()
		_ = bridge.Close()

		return classifyError(err)
	}

	acceptsImages, err := compatible(res)
	if err != nil {
		client.Close()
		_ = bridge.Close()

		return err
	}

	e.client = client
	e.bridge = bridge
	e.acceptsImages = acceptsImages

	return nil
}

// compatible checks initialize's answer names agy at MinimumVersion or later (Orca's isCompatibleAntigravityHostAcp)
// and reads agentCapabilities.promptCapabilities.image (Orca's acp-image-capability.ts:10; verified offline on agy
// 1.5.24).
func compatible(res json.RawMessage) (bool, error) {
	var init struct {
		AgentInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"agentInfo"`
		AgentCapabilities struct {
			PromptCapabilities struct {
				Image bool `json:"image"`
			} `json:"promptCapabilities"`
		} `json:"agentCapabilities"`
	}

	if err := json.Unmarshal(res, &init); err != nil {
		return false, fmt.Errorf("%w: initialize answered %w", ErrBinary, err)
	}

	if init.AgentInfo.Name != acpServerName {
		return false, fmt.Errorf("%w: the ACP server is %q, not agy", ErrBinary, init.AgentInfo.Name)
	}

	if !versionAtLeast(init.AgentInfo.Version, MinimumVersion) {
		return false, fmt.Errorf("%w: agy %s is older than %s", ErrBinary, init.AgentInfo.Version, MinimumVersion)
	}

	return init.AgentCapabilities.PromptCapabilities.Image, nil
}

// versionAtLeast compares two dotted versions; a version that does not parse is not at least anything.
func versionAtLeast(version, minimum string) bool {
	a, okA := parseVersion(version)
	b, okB := parseVersion(minimum)

	if !okA || !okB {
		return false
	}

	for i := range 3 {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}

	return true
}

func parseVersion(v string) ([3]int, bool) {
	var out [3]int

	parts := strings.Split(strings.TrimPrefix(strings.TrimSpace(v), "v"), ".")
	if len(parts) != 3 {
		return out, false
	}

	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return out, false
		}

		out[i] = n
	}

	return out, true
}

// newSession opens a session on the leased worker. mcpServers is always empty: client tools travel over
// --ide-mcp-port because agy 1.5.24 strips session/new mcpServers tools whenever a custom --agent is active
// (oh-my-pi host.ts:312). agy ignores session/new's model, so session/set_model switches it (9router-go).
func (l *lease) newSession(ctx context.Context, model string) (string, error) {
	sid, err := openSession(ctx, l.entry.client, l.entry.dir.logFile(), l.entry.bridge, l.entry.dir.Root, model)
	if err != nil && ctx.Err() == nil {
		// Only the agent's faults poison the worker, never the caller leaving.
		l.dirty = true
	}

	return sid, err
}

const maxSetupLogRead = 256 << 10

func openSession(ctx context.Context, client *Client, logPath string, bridge *MCPBridge, cwd, model string,
) (string, error) {
	logOffset := fileSize(logPath)
	errOffset := client.stderrLen()

	// ACP's session/new names the session's working folder (cwd); 9router-go leaves it out, Orca and the ACP
	// schema give it. The account's own home is the only folder the worker has.
	res, err := client.Call(ctx, "session/new", map[string]any{"cwd": cwd, "mcpServers": []any{}, "model": model})
	if err != nil {
		return "", classifyError(err)
	}

	var session struct {
		SessionID string `json:"sessionId"`
	}

	if err := json.Unmarshal(res, &session); err != nil || session.SessionID == "" {
		return "", fmt.Errorf("agy: session/new returned no sessionId")
	}

	if err := selectModel(ctx, client, session.SessionID, model); err != nil {
		return "", err
	}

	if err := verifyRelaySetup(logPath, logOffset, client.stderrSince(errOffset), bridge); err != nil {
		return "", err
	}

	return session.SessionID, nil
}

// verifyRelaySetup checks that agy loaded the relay agent instead of falling back to its default agent (which has
// agy's native node tools), and that a turn with tools actually loaded them from the --ide-mcp-port bridge.
func verifyRelaySetup(logPath string, logOffset int64, stderrChunk string, bridge *MCPBridge) error {
	diag := readFileSince(logPath, logOffset, maxSetupLogRead) + "\n" + stderrChunk

	if strings.Contains(diag, fmt.Sprintf("Agent %q not found", relayAgentName)) ||
		strings.Contains(diag, "not found, falling back to default") {
		return fmt.Errorf("%w: agy did not find %q and fell back to the default agent", ErrRelayAgent, relayAgentName)
	}

	if bridge != nil {
		if strings.Contains(diag, "Failed to preload the ide-tools MCP server") ||
			strings.Contains(diag, "MCP server ide-tools:") {
			return fmt.Errorf("%w: agy failed to connect to the --ide-mcp-port tool bridge", ErrBinary)
		}

		if !bridge.Listed() {
			return fmt.Errorf("%w: agy did not load client tools from the --ide-mcp-port bridge", ErrRelayAgent)
		}
	}

	return nil
}

func fileSize(path string) int64 {
	if path == "" {
		return 0
	}

	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}

	return fi.Size()
}

func readFileSince(path string, offset, limit int64) string {
	if path == "" {
		return ""
	}

	f, err := os.Open(path) //nolint:gosec // AccountDir's own ACP log file.
	if err != nil {
		return ""
	}
	defer f.Close() //nolint:errcheck // Read-only log inspection.

	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return ""
		}
	}

	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return ""
	}

	return string(b)
}

// release returns a healthy worker to the pool and prepares its next session in the background; a dirty or dead
// one is dropped.
func (l *lease) release() {
	p, e := l.pool, l.entry

	p.mu.Lock()
	defer p.mu.Unlock()

	if l.dirty || !e.alive() {
		p.removeLocked(e)

		return
	}

	e.inUse = false
	e.lastUsed = p.now()

	if e.sid == "" && e.bridge == nil {
		go p.refill(e, e.gen)
	}
}

// removeLocked ends a worker and clears its credential files. The caller holds p.mu.
func (p *Pool) removeLocked(e *poolEntry) {
	if p.entries[e.key] == e {
		delete(p.entries, e.key)
	}

	if e.client != nil {
		e.client.Close()
	}

	_ = e.bridge.Close()
	_ = e.dir.Clear()
}

// refill opens the next text-only session, so the following turn skips session/new. gen drops a refill that lands
// on a worker leased since. A failure leaves sid empty; the next turn then opens its own.
func (p *Pool) refill(e *poolEntry, gen uint64) {
	p.mu.Lock()
	if e.inUse || e.gen != gen || !e.alive() || e.sid != "" || e.bridge != nil {
		p.mu.Unlock()

		return
	}

	client, model, cwd, logFile := e.client, e.model, e.dir.Root, e.dir.logFile()
	p.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), poolHandshakeTTL)
	defer cancel()

	sid, err := openSession(ctx, client, logFile, nil, cwd, model)
	if err != nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if !e.inUse && e.gen == gen && e.alive() && e.sid == "" {
		e.sid = sid
		e.preparedFor = model
	}
}

func (e *poolEntry) alive() bool { return e.client != nil && e.client.alive() }

// sweepLocked drops dead and idle workers. The caller holds p.mu.
func (p *Pool) sweepLocked() {
	now := p.now()

	for _, e := range p.entries {
		if e.inUse {
			continue
		}

		if !e.alive() || now.Sub(e.lastUsed) > p.ttl {
			p.removeLocked(e)
		}
	}
}

// evictOldestIdleLocked makes room for another account when the pool is full.
func (p *Pool) evictOldestIdleLocked() {
	var oldest *poolEntry

	for _, e := range p.entries {
		if e.inUse {
			continue
		}

		if oldest == nil || e.lastUsed.Before(oldest.lastUsed) {
			oldest = e
		}
	}

	if oldest != nil {
		p.removeLocked(oldest)
	}
}

// Sweep drops idle workers now; the daemon calls it now and then so an idle account's worker ends on time.
func (p *Pool) Sweep() {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.sweepLocked()
}

// Close ends every worker.
func (p *Pool) Close() {
	p.mu.Lock()
	entries := p.entries
	p.entries = make(map[string]*poolEntry)
	p.mu.Unlock()

	for _, e := range entries {
		if e.client != nil {
			e.client.Close()
		}

		_ = e.bridge.Close()
		_ = e.dir.Clear()
	}
}
