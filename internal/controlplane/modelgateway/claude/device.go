package claude

// The device identity Claude Code presents, ported from CLIProxyAPI's
// internal/runtime/executor/helps/claude_device_profile.go (commit c5e4a6d6,
// MIT License, Copyright (c) 2025 Luis Pater, Router-For.ME).
//
// One profile is kept per account and learned only from a confirmed Claude
// Code client. The platform is pinned to the measured baseline (MacOS/arm64)
// and the software tuple must match the baseline exactly, so a client on
// another platform or a foreign User-Agent cannot replace it. User-Agent and
// cc_version come from the same profile, so the two versions cannot disagree.

import (
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultUserAgent      = "claude-cli/2.1.321 (external, cli)"
	defaultPackageVersion = "0.128.0"
	defaultRuntimeVersion = "v26.12.1"
	defaultOS             = "MacOS"
	defaultArch           = "arm64"
	deviceProfileTTL      = 7 * 24 * time.Hour
)

type cliVersion struct {
	major int
	minor int
	patch int
}

func (v cliVersion) compare(other cliVersion) int {
	switch {
	case v.major != other.major:
		if v.major > other.major {
			return 1
		}

		return -1
	case v.minor != other.minor:
		if v.minor > other.minor {
			return 1
		}

		return -1
	case v.patch != other.patch:
		if v.patch > other.patch {
			return 1
		}

		return -1
	default:
		return 0
	}
}

func parseSemver(raw string) (cliVersion, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ".")
	if len(parts) != 3 {
		return cliVersion{}, false
	}

	major, errMajor := strconv.Atoi(parts[0])
	minor, errMinor := strconv.Atoi(parts[1])
	patch, errPatch := strconv.Atoi(parts[2])

	if errMajor != nil || errMinor != nil || errPatch != nil {
		return cliVersion{}, false
	}

	return cliVersion{major: major, minor: minor, patch: patch}, true
}

// DeviceProfile is the software identity one account presents to Anthropic.
type DeviceProfile struct {
	UserAgent      string
	PackageVersion string
	RuntimeVersion string
	OS             string
	Arch           string
	version        cliVersion
	hasVersion     bool
}

// Version is the semantic version in the User-Agent, e.g. "2.1.321".
func (p DeviceProfile) Version() string {
	if p.hasVersion {
		return strconv.Itoa(p.version.major) + "." + strconv.Itoa(p.version.minor) + "." + strconv.Itoa(p.version.patch)
	}

	if version, ok := parseCLIVersion(p.UserAgent); ok {
		return strconv.Itoa(version.major) + "." + strconv.Itoa(version.minor) + "." + strconv.Itoa(version.patch)
	}

	return "2.1.321"
}

func defaultDeviceProfile() DeviceProfile {
	profile := DeviceProfile{
		UserAgent: defaultUserAgent, PackageVersion: defaultPackageVersion, RuntimeVersion: defaultRuntimeVersion,
		OS: defaultOS, Arch: defaultArch,
	}
	if version, ok := parseCLIVersion(profile.UserAgent); ok {
		profile.version = version
		profile.hasVersion = true
	}

	return profile
}

// cliVersionPattern is the prefix of every Claude Code User-Agent.
func parseCLIVersion(userAgent string) (cliVersion, bool) {
	userAgent = strings.TrimSpace(userAgent)
	if !strings.HasPrefix(userAgent, "claude-cli/") {
		return cliVersion{}, false
	}

	rest := userAgent[len("claude-cli/"):]
	end := strings.IndexAny(rest, " (\t")
	if end >= 0 {
		rest = rest[:end]
	}

	return parseSemver(rest)
}

type claudeUserAgent struct {
	version          cliVersion
	entrypoint       string
	agentSDKVersion  string
	profileUserAgent string
	requestFields    []string
}

// parseClaudeUserAgent separates client identity from opaque request fields.
// Parsing a valid User-Agent does not establish native-client eligibility.
func parseClaudeUserAgent(userAgent string) (claudeUserAgent, bool) {
	for _, char := range userAgent {
		if (char < ' ' && char != '\t') || char == '\x7f' {
			return claudeUserAgent{}, false
		}
	}

	userAgent = strings.TrimSpace(userAgent)

	prefix, comment, ok := strings.Cut(userAgent, "(")
	if !ok || !strings.HasSuffix(comment, ")") || prefix == strings.TrimSpace(prefix) {
		return claudeUserAgent{}, false
	}

	product := strings.TrimSpace(prefix)

	versionText, okVersion := strings.CutPrefix(product, "claude-cli/")
	if !okVersion || !validSemver(versionText) {
		return claudeUserAgent{}, false
	}

	version, okVersion := parseCLIVersion(product)
	if !okVersion {
		return claudeUserAgent{}, false
	}

	comment = strings.TrimSuffix(comment, ")")
	if strings.ContainsAny(comment, "()") {
		return claudeUserAgent{}, false
	}

	fields := strings.Split(comment, ",")
	if len(fields) < 2 || !strings.EqualFold(strings.TrimSpace(fields[0]), "external") {
		return claudeUserAgent{}, false
	}

	entrypoint := strings.ToLower(strings.TrimSpace(fields[1]))
	if entrypoint == "" {
		return claudeUserAgent{}, false
	}

	parsed := claudeUserAgent{version: version, entrypoint: entrypoint, profileUserAgent: userAgent}
	stableFields := []string{fields[0], fields[1]}

	seen := make(map[string]struct{})
	for _, field := range fields[2:] {
		name, value, okField := strings.Cut(strings.TrimSpace(field), "/")
		if !okField || !validUserAgentFieldName(name) || strings.TrimSpace(value) == "" {
			return claudeUserAgent{}, false
		}

		name = strings.ToLower(name)
		if _, duplicate := seen[name]; duplicate {
			return claudeUserAgent{}, false
		}

		seen[name] = struct{}{}

		if name == "agent-sdk" {
			if !validSemver(value) {
				return claudeUserAgent{}, false
			}

			parsed.agentSDKVersion = value
			stableFields = append(stableFields, field)
		} else {
			parsed.requestFields = append(parsed.requestFields, field)
		}
	}

	if len(parsed.requestFields) > 0 {
		parsed.profileUserAgent = prefix + "(" + strings.Join(stableFields, ",") + ")"
	}

	return parsed, true
}

func validSemver(raw string) bool {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return false
	}

	for _, part := range parts {
		if part == "" {
			return false
		}

		for i := range len(part) {
			if part[i] < '0' || part[i] > '9' {
				return false
			}
		}
	}

	return true
}

func validUserAgentFieldName(name string) bool {
	if name == "" {
		return false
	}

	for _, char := range name {
		if (char >= 'a' && char <= 'z') || (char >= 'A' && char <= 'Z') || (char >= '0' && char <= '9') ||
			strings.ContainsRune("!#$%&'*+-.^_`|~", char) {
			continue
		}

		return false
	}

	return true
}

// plausibleVersion accepts patch releases in the baseline's release line: Claude
// Code auto-updates in the background, so a newer patch is still the same client.
func plausibleVersion(candidate, baseline cliVersion) bool {
	return candidate.major == baseline.major && candidate.minor == baseline.minor && candidate.patch >= baseline.patch
}

func plausiblePackageVersion(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if !validSemver(candidate) {
		return false
	}

	candidateVersion, okCandidate := parseSemver(candidate)
	baselineVersion, okBaseline := parseSemver(defaultPackageVersion)

	return okCandidate && okBaseline && candidateVersion.compare(baselineVersion) >= 0
}

func plausibleRuntimeVersion(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if !strings.HasPrefix(candidate, "v") || !validSemver(strings.TrimPrefix(candidate, "v")) {
		return false
	}

	candidateVersion, okCandidate := parseSemver(strings.TrimPrefix(candidate, "v"))
	baselineVersion, okBaseline := parseSemver(strings.TrimPrefix(defaultRuntimeVersion, "v"))

	return okCandidate && okBaseline && candidateVersion.compare(baselineVersion) >= 0
}

// candidateProfile extracts the software identity a confirmed client sent. The
// platform is always the baseline's, never the client's.
func candidateProfile(headers http.Header) (DeviceProfile, bool) {
	userAgent, ok := parseClaudeUserAgent(headerValue(headers, "User-Agent"))
	if !ok {
		return DeviceProfile{}, false
	}

	baseline := defaultDeviceProfile()
	if !plausibleVersion(userAgent.version, baseline.version) {
		return DeviceProfile{}, false
	}

	packageVersion := headerValue(headers, "X-Stainless-Package-Version")
	if !plausiblePackageVersion(packageVersion) {
		return DeviceProfile{}, false
	}

	runtimeVersion := headerValue(headers, "X-Stainless-Runtime-Version")
	if !plausibleRuntimeVersion(runtimeVersion) {
		return DeviceProfile{}, false
	}

	return DeviceProfile{
		UserAgent: userAgent.profileUserAgent, PackageVersion: strings.TrimSpace(packageVersion),
		RuntimeVersion: strings.TrimSpace(runtimeVersion), OS: baseline.OS, Arch: baseline.Arch,
		version: userAgent.version, hasVersion: true,
	}, true
}

type deviceProfileEntry struct {
	profile DeviceProfile
	expire  time.Time
}

var deviceProfiles = struct {
	sync.Mutex
	entries map[string]deviceProfileEntry
}{entries: map[string]deviceProfileEntry{}}

// LearnDeviceProfile records a confirmed client's software identity for the
// account, keeping the newest patch. A candidate only replaces a cached profile
// when its version is greater (shouldUpgradeClaudeDeviceProfile).
func LearnDeviceProfile(accountKey string, headers http.Header) {
	candidate, ok := candidateProfile(headers)
	if !ok || accountKey == "" {
		return
	}

	deviceProfiles.Lock()
	defer deviceProfiles.Unlock()

	now := time.Now()

	entry, cached := deviceProfiles.entries[accountKey]
	cachedValid := cached && entry.expire.After(now) && entry.profile.UserAgent != ""
	if cachedValid && candidate.version.compare(entry.profile.version) <= 0 {
		entry.expire = now.Add(deviceProfileTTL)
		deviceProfiles.entries[accountKey] = entry

		return
	}

	deviceProfiles.entries[accountKey] = deviceProfileEntry{profile: candidate, expire: now.Add(deviceProfileTTL)}
}

// ResolveDeviceProfile returns the account's learned profile, or the baseline.
func ResolveDeviceProfile(accountKey string) DeviceProfile {
	deviceProfiles.Lock()
	defer deviceProfiles.Unlock()

	now := time.Now()

	if entry, ok := deviceProfiles.entries[accountKey]; ok && entry.expire.After(now) && entry.profile.UserAgent != "" {
		return entry.profile
	}

	return defaultDeviceProfile()
}

func resetDeviceProfilesForTest() {
	deviceProfiles.Lock()
	deviceProfiles.entries = map[string]deviceProfileEntry{}
	deviceProfiles.Unlock()
}
