package keepalive

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/akmatori/akmatori/internal/database"
)

type kubeTransport struct {
	base  http.RoundTripper
	token string
}

func (t kubeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header = r.Header.Clone()
	r.Header.Set("Authorization", "Bearer "+t.token)
	r.Header.Set("Accept", "application/json")
	return t.base.RoundTrip(r)
}

type kubeClient struct {
	http *http.Client
	base string
}

func (e *Engine) kube() (*kubeClient, error) {
	cfg := e.currentConfig()
	if cfg.KubernetesInstanceID == 0 {
		return nil, errors.New("no Kubernetes connector configured")
	}
	conn, err := e.connection(cfg.KubernetesInstanceID, "kubernetes")
	if err != nil {
		return nil, err
	}
	endpoint, _ := conn.Settings["k8s_url"].(string)
	token, _ := conn.Settings["k8s_token"].(string)
	ca, _ := conn.Settings["k8s_ca_cert"].(string)
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, errors.New("invalid Kubernetes API URL")
	}
	if token == "" {
		return nil, errors.New("Kubernetes bearer token is not configured")
	}
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if verify, ok := conn.Settings["k8s_verify_ssl"].(bool); ok && !verify {
		tlsConfig.InsecureSkipVerify = true
	} // explicit existing connector setting
	if ca != "" {
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM([]byte(ca)) {
			return nil, errors.New("invalid Kubernetes CA PEM")
		}
		tlsConfig.RootCAs = pool
	}
	transport := &http.Transport{TLSClientConfig: tlsConfig, Proxy: http.ProxyFromEnvironment, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second}
	return &kubeClient{base: strings.TrimRight(endpoint, "/"), http: &http.Client{Timeout: 12 * time.Second, Transport: kubeTransport{transport, token}, CheckRedirect: func(r *http.Request, v []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}
func (e *Engine) allowedNamespace(ns string) bool {
	cfg := e.currentConfig()
	return validNamespace(ns) && contains(cfg.Namespaces, ns)
}
func resourcePath(ns, resource, name string) (string, error) {
	if !validNamespace(ns) || name != "" && !objectName.MatchString(name) {
		return "", errors.New("invalid Kubernetes namespace or resource name")
	}
	prefix := "/api/v1"
	switch resource {
	case "pods", "services", "endpoints", "configmaps", "events":
	case "deployments", "statefulsets", "replicasets":
		prefix = "/apis/apps/v1"
	case "ingresses":
		prefix = "/apis/networking.k8s.io/v1"
	default:
		return "", errors.New("resource not in read allowlist")
	}
	path := prefix + "/namespaces/" + ns + "/" + resource
	if name != "" {
		path += "/" + name
	}
	return path, nil
}
func (e *Engine) kubeRead(ctx context.Context, ns, resource, name string, ttl time.Duration) (map[string]interface{}, error) {
	if !e.allowedNamespace(ns) {
		return nil, errors.New("namespace outside configured team scope")
	}
	path, err := resourcePath(ns, resource, name)
	if err != nil {
		return nil, err
	}
	k, err := e.kube()
	if err != nil {
		return nil, err
	}
	defer k.close()
	endpoint := k.base + path
	if name == "" {
		endpoint += "?limit=200"
	}
	var combined map[string]interface{}
	for page := 0; page < 10; page++ {
		raw, err := e.guard.Do(ctx, k.http, "GET", endpoint, nil, ttl)
		if err != nil {
			return nil, err
		}
		var data map[string]interface{}
		if err = json.Unmarshal(raw, &data); err != nil {
			return nil, errors.New("invalid Kubernetes JSON response")
		}
		if combined == nil {
			combined = data
		} else {
			combined["items"] = append(items(combined), items(data)...)
		}
		next, _ := nested(data, "metadata", "continue").(string)
		if name != "" || next == "" {
			return combined, nil
		}
		endpoint = k.base + path + "?limit=200&continue=" + url.QueryEscape(next)
	}
	return nil, errors.New("Kubernetes list exceeds P0 inventory page budget; narrow the namespace scope")
}
func (k *kubeClient) close() {
	if t, ok := k.http.Transport.(kubeTransport); ok {
		if base, ok := t.base.(*http.Transport); ok {
			base.CloseIdleConnections()
		}
	}
}
func (e *Engine) kubeLogs(ctx context.Context, ns, name string) (string, error) {
	if !e.allowedNamespace(ns) || !objectName.MatchString(name) {
		return "", errors.New("invalid pod log scope")
	}
	k, err := e.kube()
	if err != nil {
		return "", err
	}
	defer k.close()
	endpoint := k.base + "/api/v1/namespaces/" + ns + "/pods/" + name + "/log?sinceSeconds=300&tailLines=100&limitBytes=32768"
	raw, err := e.guard.Do(ctx, k.http, "GET", endpoint, nil, 10*time.Second)
	return e.redact(string(raw)), err
}
func (e *Engine) accessReview(ctx context.Context, ns, verb, resource string) (bool, error) {
	k, err := e.kube()
	if err != nil {
		return false, err
	}
	defer k.close()
	group := ""
	if resource == "deployments" {
		group = "apps"
	}
	body := []byte(jsonString(map[string]interface{}{"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview", "spec": map[string]interface{}{"resourceAttributes": map[string]interface{}{"namespace": ns, "verb": verb, "group": group, "resource": resource}}}))
	raw, err := e.guard.Do(ctx, k.http, "POST", k.base+"/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", body, 0)
	if err != nil {
		return false, err
	}
	var response map[string]interface{}
	json.Unmarshal(raw, &response)
	allowed, _ := nested(response, "status", "allowed").(bool)
	return allowed, nil
}
func nested(m map[string]interface{}, path ...string) interface{} {
	var v interface{} = m
	for _, p := range path {
		next, ok := v.(map[string]interface{})
		if !ok {
			return nil
		}
		v = next[p]
	}
	return v
}
func items(m map[string]interface{}) []interface{} {
	list, _ := m["items"].([]interface{})
	return list
}
func number(v interface{}) float64   { n, _ := v.(float64); return n }
func textValue(v interface{}) string { s, _ := v.(string); return s }

func (e *Engine) kubernetesPatch(ctx context.Context, task *Task, req RepairRequest) (string, error) {
	if !e.allowedNamespace(req.Namespace) || task.Scope != "namespace:"+req.Namespace {
		return "", errors.New("write namespace is outside this incident's scope")
	}
	raw, err := json.Marshal(req.Patch)
	if err != nil {
		return "", err
	}
	if err = validatePatch(req.Resource, raw); err != nil {
		return "", err
	}
	resource := fmt.Sprintf("kubernetes:%d/%s", e.currentConfig().KubernetesInstanceID, req.Namespace)
	if err = e.TryLock(task.ID, resource); err != nil {
		return "", err
	}
	path, err := resourcePath(req.Namespace, req.Resource, req.Name)
	if err != nil || req.Name == "" {
		return "", errors.New("a concrete resource name is required")
	}
	before, err := e.kubeRead(ctx, req.Namespace, req.Resource, req.Name, 0)
	if err != nil {
		return "", err
	}
	if protectedObject(before) {
		return "", errors.New("checker, scoring, traffic-generator or explicitly protected resource is read-only")
	}
	if err := validateWorkloadAuthority(before, req.Patch); err != nil {
		return "", err
	}
	// A named list may only target existing containers. No sidecars or new
	// credential-bearing executable workloads can be added by a patch.
	if req.Resource == "deployments" || req.Resource == "statefulsets" {
		for _, kind := range []string{"containers", "initContainers"} {
			requested, _ := nested(req.Patch, "spec", "template", "spec", kind).([]interface{})
			existing, _ := nested(before, "spec", "template", "spec", kind).([]interface{})
			for _, v := range requested {
				m := v.(map[string]interface{})
				found := false
				for _, c := range existing {
					cm, _ := c.(map[string]interface{})
					if cm["name"] == m["name"] {
						found = true
					}
				}
				if !found {
					return "", errors.New("patch may only change existing containers")
				}
			}
		}
	}
	rv := textValue(nested(before, "metadata", "resourceVersion"))
	if rv == "" {
		return "", errors.New("resourceVersion missing; refusing unchecked write")
	}
	reverse := reversePatch(before, req.Patch)
	e.mu.Lock()
	beforeFailures := e.failureCounts[task.Scope]
	e.mu.Unlock()
	op := Operation{TaskID: task.ID, TargetKind: req.Resource, BeforeFailures: beforeFailures, Kind: "kubernetes_patch", Resource: resource, Namespace: req.Namespace, Name: req.Name, Status: "running", Patch: string(raw), Before: jsonString(reverse), Message: e.redact(limit(req.Reason, 2000))}
	if err = e.db.Create(&op).Error; err != nil {
		return "", err
	}
	patch := map[string]interface{}{}
	json.Unmarshal(raw, &patch)
	patch["metadata"] = map[string]interface{}{"resourceVersion": rv}
	k, err := e.kube()
	if err != nil {
		return "", err
	}
	defer k.close()
	result, err := e.guard.Do(ctx, k.http, "PATCH", k.base+path, []byte(jsonString(patch)), 0)
	if err != nil {
		e.db.Model(&op).Updates(map[string]interface{}{"status": "unknown", "message": "Patch request failed; remote acceptance may be uncertain: " + err.Error()})
		return "", err
	}
	var after map[string]interface{}
	if err = json.Unmarshal(result, &after); err != nil {
		return "", errors.New("invalid patch response; verify current state")
	}
	e.db.Model(&op).Updates(map[string]interface{}{"status": "completed", "after": jsonString(project(after, req.Patch))})
	e.guard.Clear()
	e.note(task.ID, "repair", fmt.Sprintf("Patched %s/%s in %s: %s", req.Resource, req.Name, req.Namespace, req.Reason)+" patch="+e.redact(jsonString(sanitize(req.Patch))))
	return e.redact(limit(jsonString(sanitize(after)), 24000)), nil
}

func (e *Engine) TestConnections(ctx context.Context) (map[string]interface{}, error) {
	cfg := e.currentConfig()
	out := map[string]interface{}{}
	results := []map[string]interface{}{}
	if cfg.KubernetesInstanceID != 0 {
		for _, ns := range cfg.Namespaces {
			pods, err := e.kubeRead(ctx, ns, "pods", "", 0)
			r := map[string]interface{}{"namespace": ns, "reachable": err == nil, "pods": len(items(pods))}
			if err != nil {
				r["error"] = err.Error()
			} else {
				for _, verb := range []string{"list", "watch", "patch"} {
					res := "pods"
					if verb == "patch" {
						res = "deployments"
					}
					allowed, err := e.accessReview(ctx, ns, verb, res)
					r[verb+"_"+res] = allowed
					if err != nil {
						r[verb+"_error"] = err.Error()
					}
				}
			}
			results = append(results, r)
		}
	}
	out["kubernetes"] = results
	if cfg.SSHInstanceID != 0 {
		result, err := e.sshCall(ctx, nil, "ssh.test_connectivity", "", "")
		if err != nil {
			out["ssh"] = map[string]interface{}{"error": err.Error()}
		} else {
			out["ssh"] = result
		}
	}
	httpResults := []map[string]interface{}{}
	for _, check := range cfg.HTTPChecks {
		ok, evidence := e.checkHTTP(ctx, check, 0)
		httpResults = append(httpResults, map[string]interface{}{"name": check.Name, "healthy": ok, "evidence": evidence})
	}
	out["http"] = httpResults
	if cfg.KubernetesInstanceID == 0 && cfg.SSHInstanceID == 0 && len(cfg.HTTPChecks) == 0 {
		return nil, errors.New("no connections configured")
	}
	return out, nil
}

func (e *Engine) inventoryObject(resource, ns string, obj map[string]interface{}) {
	name := textValue(nested(obj, "metadata", "name"))
	if name != "" {
		e.saveInventory(resource, ns, name, database.JSONB(obj))
	}
}
