package mcp

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
)

// Answers are built from what is allowed, so a new field stays hidden until
// someone adds it: numbers and booleans pass, strings only under these keys.
var safeKeys = words(`account action actor actorId actorName addr address addressedAt addresses agentVersion alias allow arch assignedAt at
	authority authorityId backupAt balancerId baseDomain baseSha block boundBy branch bucket builder by cause certificateId challengeZone
	channel channels checkedAt closedAt code comment concurrencyPolicy connection container containerCidr containerId contentType created
	createdAt createdBy credentialType current database databaseId databases day defaultBranch defaultVersion deletedAt delivery
	description detail digest direction directoryUrl diskPath dnsName dockerVersion dockerfile domainId domains driver dst dstName dump
	effect email end endedAt endpoint endpointId endpointName endpointUrl endpoints engine envNames envPrefix environment environments error
	evaluatedAt evictionPolicy exceptAction exempt expected expiresAt extensions features field fingerprint finishedAt fix from fromName
	fullName gateway groups health hint historySince holder homeRegion hookError host hostname hosts id idleTimeout image imageDigest
	ingressNodes instance ip ips issuer issuerName job kernel kind label lastActive lastAt lastBackup lastCheckedAt lastDeployAt lastDigest
	lastError lastHandshake lastLoginAt lastModified lastObject lastPulledAt lastPushedAt lastRunAt lastSeenAt lastSha lastSuccess
	lastSuccessAt lastUsedAt lastUsedIp lastWebhookAt latest latestError level lines link listError listen listenersAt location logLevel lsn
	measuredAt mediaType members memoryMode meshCidr meshIp message method metric minTls missing mode moved movedAt msg name nameServers
	names network newAddress newIp newProblem newStep next nextAttemptAt nextRunAt node nodeId nodeName nodes notAfter notBefore note notes
	ns oldAddress oldIp op openedAt os outcome owner ownerId ownerKind path paths peers pending period persistence phase pinnedHosts
	platform platforms policies policy poolId port portMode portName ports prefix preset principalId principalType problem problems project
	projectId projects protocol provider providerId providerType publicIp publicIpError publicKey pushedAt rcode readHost reason receiver
	record recordErrors recoveredTo redirectTo ref region regionNote regions registryHost releasedAt repo repository resource retryAt
	reusableAt revision revokedAt role rule ruleId ruleset runId schedule scheme scope security seen serial server serverId service
	serviceCidr serviceId services severity sha shared since size snapshot source sources src srcName standby start startedAt state status
	statusAt statusUpdatedAt step strategy stream subnet suffix suggested suggestions summary switchedAt tag tagPrefix tags target
	targetTime targetZone targets taskId time timezone title tls tlsScheme to trigger trust type types updatedAt updatedBy usedBy userAgent
	users validUntil verdict version versions vip volumes warnings webUrl why wildcardPolicy workingDir zone zones __name__`)

// Strings an operation may also show.
var extraKeys = map[string]map[string]bool{
	"listDomainRecords":  words("value values content"),
	"listDNSRecords":     words("value values"),
	"lookupDNS":          words("value values"),
	"queryDns":           words("value values"),
	"getGlobalDNS":       words("value values"),
	"checkGlobalDNS":     words("value values"),
	"getDomainChallenge": words("value values"),
	"listDomainNames":    words("value values"),
	"listMetricNames":    words("items"),
}

// Under these keys only the names are kept.
var nameKeys = words("env sharedEnv variables buildArgs secrets headers")

func words(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// Filter reduces an operation's JSON answer to what an agent may see.
func Filter(op string, body []byte) ([]byte, error) {
	if len(body) == 0 {
		return body, nil
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return nil, errors.New("the answer is not JSON, so it cannot be checked for secrets and is withheld")
	}
	out, _ := filter(v, "", extraKeys[op])
	return json.Marshal(out)
}

func filter(v any, key string, extra map[string]bool) (any, bool) {
	switch x := v.(type) {
	case map[string]any:
		if nameKeys[key] {
			names := make([]string, 0, len(x))
			for k := range x {
				names = append(names, k)
			}
			slices.Sort(names)
			return names, true
		}
		out := map[string]any{}
		for k, val := range x {
			if f, ok := filter(val, k, extra); ok {
				out[k] = f
			}
		}
		return out, true
	case []any:
		out := []any{}
		for _, val := range x {
			if s, ok := val.(string); ok && nameKeys[key] {
				name, _, _ := strings.Cut(s, "=")
				out = append(out, name)
			} else if f, ok := filter(val, key, extra); ok {
				out = append(out, f)
			}
		}
		return out, true
	case string:
		if safeKeys[key] || extra[key] {
			return Mask(x), true
		}
		return nil, false
	}
	return v, true
}

// What secrets look like in text that is otherwise readable, such as logs.
// It cannot catch everything.
var masks = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(-----END [A-Z ]*PRIVATE KEY-----|$)`), "***private key***"},
	{regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^/\s:@]*):([^/\s@]+)@`), "${1}${2}:***@"},
	{regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`), "${1} ***"},
	{regexp.MustCompile(`(?i)([A-Za-z0-9_-]*(?:password|passwd|pwd|secret|token|api[_-]?key|access[_-]?key|credential)[A-Za-z0-9_-]*["']?\s*[:=]\s*["']?)[^\s"',;&]+`), "${1}***"},
	{regexp.MustCompile(`\b(syn_[a-z]+_[a-z0-9]{10,}|AKIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9_-]{20,}|eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+)`), "***"},
}

// Mask hides text that looks like a secret.
func Mask(s string) string {
	for _, m := range masks {
		s = m.re.ReplaceAllString(s, m.with)
	}
	return s
}

// MergePatch applies an RFC 7386 JSON merge patch: null removes a key.
func MergePatch(document, patch []byte) ([]byte, error) {
	var d, p any
	if err := json.Unmarshal(document, &d); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(patch, &p); err != nil {
		return nil, err
	}
	return json.Marshal(merge(d, p))
}

func merge(d, p any) any {
	patch, ok := p.(map[string]any)
	if !ok {
		return p
	}
	out, ok := d.(map[string]any)
	if !ok {
		out = map[string]any{}
	}
	for k, v := range patch {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = merge(out[k], v)
		}
	}
	return out
}
