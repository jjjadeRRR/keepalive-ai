package keepalive

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/akmatori/akmatori/internal/database"
)

var secretKeyPattern = regexp.MustCompile(`(?i)(password|passwd|(^|[_-])pass($|[_-])|secret|token|authorization|credential|private.?key|api.?key|kubeconfig|(^|[_-])dsn($|[_-])|connection.?string)`)
var uriCredentialPattern = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/@\s]+:[^/@\s]+@`)
var secretTextPattern = regexp.MustCompile(`(?i)(authorization|password|token|secret|api[_-]?key)(["']?\s*[:=]\s*["']?)([^\s,"'<>]+)`)

func sensitiveKey(s string) bool  { return secretKeyPattern.MatchString(s) }
func (e *Engine) refreshSecrets() { e.mu.Lock(); defer e.mu.Unlock(); e.refreshSecretsLocked() }
func (e *Engine) refreshSecretsLocked() {
	var rows []database.ToolInstance
	e.db.Where("id IN ?", []uint{e.config.KubernetesInstanceID, e.config.SSHInstanceID}).Find(&rows)
	e.secretValues = nil
	var walk func(string, interface{})
	walk = func(key string, value interface{}) {
		switch v := value.(type) {
		case string:
			if sensitiveKey(key) && len(v) > 5 {
				e.secretValues = append(e.secretValues, v)
			}
		case map[string]interface{}:
			for k, x := range v {
				walk(k, x)
			}
		case database.JSONB:
			for k, x := range v {
				walk(k, x)
			}
		case []interface{}:
			for _, x := range v {
				walk(key, x)
			}
		}
	}
	for _, r := range rows {
		walk("", r.Settings)
	}
}
func (e *Engine) redactLocked(s string) string {
	for _, v := range e.secretValues {
		s = strings.ReplaceAll(s, v, "[REDACTED]")
	}
	return uriCredentialPattern.ReplaceAllString(secretTextPattern.ReplaceAllString(s, "$1$2[REDACTED]"), "${1}[REDACTED]@")
}
func (e *Engine) redact(s string) string { e.mu.Lock(); defer e.mu.Unlock(); return e.redactLocked(s) }
func sanitize(v interface{}) interface{} {
	switch x := v.(type) {
	case database.JSONB:
		return sanitize(map[string]interface{}(x))
	case map[string]interface{}:
		out := make(map[string]interface{}, len(x))
		for k, value := range x {
			if k == "managedFields" || k == "kubectl.kubernetes.io/last-applied-configuration" {
				continue
			}
			if sensitiveKey(k) {
				out[k] = "[REDACTED]"
				continue
			}
			if k == "value" {
				if name, ok := x["name"].(string); ok && sensitiveKey(name) {
					out[k] = "[REDACTED]"
					continue
				}
			}
			out[k] = sanitize(value)
		}
		return out
	case []interface{}:
		out := make([]interface{}, len(x))
		for i, y := range x {
			out[i] = sanitize(y)
		}
		return out
	case string:
		return uriCredentialPattern.ReplaceAllString(secretTextPattern.ReplaceAllString(x, "$1$2[REDACTED]"), "${1}[REDACTED]@")
	default:
		return v
	}
}

// Validate a deliberately small patch language. Never accept arbitrary API
// paths, metadata, RBAC, pod volumes or security settings from a worker.
func validatePatch(resource string, raw []byte) error {
	if len(raw) == 0 || len(raw) > 32768 {
		return errors.New("patch must be nonempty and at most 32 KiB")
	}
	var p map[string]interface{}
	if err := json.Unmarshal(raw, &p); err != nil || len(p) == 0 {
		return errors.New("patch must be a JSON object")
	}
	switch resource {
	case "deployments", "statefulsets":
		if err := onlyKeys(p, "spec"); err != nil {
			return err
		}
		spec, ok := p["spec"].(map[string]interface{})
		if !ok {
			return errors.New("spec object required")
		}
		if err := onlyKeys(spec, "replicas", "template"); err != nil {
			return err
		}
		if n, ok := spec["replicas"]; ok {
			f, ok := n.(float64)
			if !ok || f < 1 || f > 20 || f != float64(int(f)) {
				return errors.New("replicas must be an integer from 1 to 20")
			}
		}
		if temp, ok := spec["template"]; ok {
			m, ok := temp.(map[string]interface{})
			if !ok {
				return errors.New("template object required")
			}
			if err := onlyKeys(m, "spec"); err != nil {
				return err
			}
			pod, ok := m["spec"].(map[string]interface{})
			if !ok {
				return errors.New("template.spec object required")
			}
			if err := onlyKeys(pod, "containers", "initContainers"); err != nil {
				return err
			}
			for _, key := range []string{"containers", "initContainers"} {
				if rawContainers, ok := pod[key]; ok {
					containers, ok := rawContainers.([]interface{})
					if !ok || len(containers) == 0 || len(containers) > 16 {
						return errors.New("nonempty container patch list required")
					}
					for _, v := range containers {
						c, ok := v.(map[string]interface{})
						if !ok {
							return errors.New("container object required")
						}
						if err := onlyKeys(c, "name", "command", "args", "env", "resources"); err != nil {
							return err
						}
						name, ok := c["name"].(string)
						if !ok || !dnsName.MatchString(name) {
							return errors.New("container name required")
						}
						if env, ok := c["env"]; ok {
							list, ok := env.([]interface{})
							if !ok || len(list) > 100 {
								return errors.New("env must be a bounded list")
							}
							for _, item := range list {
								m, ok := item.(map[string]interface{})
								if !ok {
									return errors.New("env object required")
								}
								if err := onlyKeys(m, "name", "value"); err != nil {
									return err
								}
								n, ok := m["name"].(string)
								if !ok || n == "" || sensitiveKey(n) || contains([]string{"LD_PRELOAD", "LD_LIBRARY_PATH", "PYTHONPATH", "PYTHONSTARTUP", "NODE_OPTIONS", "JAVA_TOOL_OPTIONS", "JDK_JAVA_OPTIONS", "BASH_ENV", "ENV", "COMMAND", "SCRIPT"}, n) {
									return errors.New("credential environment variables cannot be changed")
								}
								if v, ok := m["value"]; ok && v != nil {
									if _, ok := v.(string); !ok {
										return errors.New("env values must be strings")
									}
								}
							}
						}
						if resources, ok := c["resources"]; ok {
							m, ok := resources.(map[string]interface{})
							if !ok {
								return errors.New("resources object required")
							}
							if err := onlyKeys(m, "limits", "requests"); err != nil {
								return err
							}
							for _, v := range m {
								kv, ok := v.(map[string]interface{})
								if !ok {
									return errors.New("resource limits/requests object required")
								}
								if err := onlyKeys(kv, "cpu", "memory"); err != nil {
									return err
								}
								for _, v := range kv {
									if v != nil {
										q, ok := v.(string)
										if !ok || !regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|Ki|Mi|Gi)?$`).MatchString(q) {
											return errors.New("invalid resource quantity")
										}
									}
								}
							}
						}
						for _, k := range []string{"args", "command"} {
							if value, ok := c[k]; ok && value != nil {
								list, ok := value.([]interface{})
								if !ok || len(list) != 0 {
									return errors.New("P0 only permits resetting command/args to image defaults; executable replacement requires P1 policy")
								}
								for _, v := range list {
									s, ok := v.(string)
									if !ok || len(s) > 2000 {
										return errors.New("command argument must be a bounded string")
									}
								}
							}
						}
						if image, ok := c["image"]; ok {
							s, ok := image.(string)
							if !ok || len(s) > 255 || strings.ContainsAny(s, " \n\t") {
								return errors.New("invalid image reference")
							}
						}
					}
				}
			}
		}
	case "services":
		if err := onlyKeys(p, "spec"); err != nil {
			return err
		}
		spec, ok := p["spec"].(map[string]interface{})
		if !ok {
			return errors.New("spec object required")
		}
		if err := onlyKeys(spec, "selector", "ports"); err != nil {
			return err
		}
		if selector, ok := spec["selector"]; ok {
			m, ok := selector.(map[string]interface{})
			if !ok || len(m) == 0 {
				return errors.New("nonempty selector required")
			}
			for k, v := range m {
				if len(k) > 253 {
					return errors.New("invalid selector")
				}
				s, ok := v.(string)
				if !ok || len(s) > 63 {
					return errors.New("invalid selector value")
				}
			}
		}
		if ports, ok := spec["ports"]; ok {
			list, ok := ports.([]interface{})
			if !ok || len(list) == 0 || len(list) > 16 {
				return errors.New("bounded ports list required")
			}
			for _, v := range list {
				m, ok := v.(map[string]interface{})
				if !ok {
					return errors.New("port object required")
				}
				if err := onlyKeys(m, "name", "port", "targetPort", "protocol"); err != nil {
					return err
				}
				for _, k := range []string{"port", "targetPort"} {
					if v, ok := m[k]; ok {
						switch value := v.(type) {
						case float64:
							if value < 1 || value > 65535 || value != float64(int(value)) {
								return errors.New("invalid port")
							}
						case string:
							if k != "targetPort" || !dnsName.MatchString(value) {
								return errors.New("invalid named targetPort")
							}
						default:
							return errors.New("invalid port value")
						}
					}
				}
			}
		}
	case "configmaps":
		return errors.New("P0 does not mutate ConfigMaps: mounted configuration may be executable; use scoped workload env repairs")
	default:
		return errors.New("resource is not in the autonomous write allowlist")
	}
	return nil
}
func onlyKeys(m map[string]interface{}, allowed ...string) error {
	for k := range m {
		if !contains(allowed, k) {
			return fmt.Errorf("patch field %q is not permitted", k)
		}
	}
	return nil
}

// project and reversePatch preserve only touched fields and keyed-list items.
// This is a rollback journal, never a restore of the discovered initial state.
func project(current, shape interface{}) interface{} {
	switch s := shape.(type) {
	case map[string]interface{}:
		c, _ := current.(map[string]interface{})
		out := map[string]interface{}{}
		for k, v := range s {
			out[k] = project(c[k], v)
		}
		return out
	case []interface{}:
		if len(s) > 0 {
			if first, ok := s[0].(map[string]interface{}); ok && first["name"] != nil {
				c, _ := current.([]interface{})
				out := []interface{}{}
				for _, item := range s {
					m := item.(map[string]interface{})
					var found interface{}
					for _, v := range c {
						cm, ok := v.(map[string]interface{})
						if ok && cm["name"] == m["name"] {
							found = cm
							break
						}
					}
					out = append(out, project(found, m))
				}
				return out
			}
		}
		return current
	default:
		return current
	}
}
func reversePatch(current, shape interface{}) interface{} {
	switch s := shape.(type) {
	case map[string]interface{}:
		c, _ := current.(map[string]interface{})
		out := map[string]interface{}{}
		for k, v := range s {
			out[k] = reversePatch(c[k], v)
		}
		return out
	case []interface{}:
		if len(s) > 0 {
			if first, ok := s[0].(map[string]interface{}); ok && first["name"] != nil {
				c, _ := current.([]interface{})
				out := []interface{}{}
				for _, item := range s {
					m := item.(map[string]interface{})
					var found interface{}
					for _, v := range c {
						cm, ok := v.(map[string]interface{})
						if ok && cm["name"] == m["name"] {
							found = cm
							break
						}
					}
					rev := reversePatch(found, m).(map[string]interface{})
					rev["name"] = m["name"]
					if found == nil {
						rev["$patch"] = "delete"
					}
					out = append(out, rev)
				}
				return out
			}
		}
		return current
	default:
		return current
	}
}

// Executable configuration must not inherit ambient cluster/host authority.
func validateWorkloadAuthority(current, patch map[string]interface{}) error {
	relevant := false
	for _, kind := range []string{"containers", "initContainers"} {
		changes, _ := nested(patch, "spec", "template", "spec", kind).([]interface{})
		for _, v := range changes {
			m, _ := v.(map[string]interface{})
			for _, key := range []string{"env", "command", "args"} {
				if _, ok := m[key]; ok {
					relevant = true
				}
			}
		}
	}
	if !relevant {
		return nil
	}
	pod, _ := nested(current, "spec", "template", "spec").(map[string]interface{})
	automount, ok := pod["automountServiceAccountToken"].(bool)
	if !ok || automount {
		return errors.New("configuration changes require automountServiceAccountToken:false on the existing workload")
	}
	for _, key := range []string{"hostNetwork", "hostPID", "hostIPC"} {
		if value, _ := pod[key].(bool); value {
			return errors.New("autonomous configuration changes cannot reuse host namespaces")
		}
	}
	volumes, _ := pod["volumes"].([]interface{})
	for _, v := range volumes {
		m, _ := v.(map[string]interface{})
		if m["hostPath"] != nil {
			return errors.New("autonomous configuration changes cannot reuse hostPath mounts")
		}
		sources, _ := nested(m, "projected", "sources").([]interface{})
		for _, v := range sources {
			m, _ := v.(map[string]interface{})
			if m["serviceAccountToken"] != nil {
				return errors.New("explicit service-account credential projection is not permitted")
			}
		}
	}
	for _, kind := range []string{"containers", "initContainers"} {
		containers, _ := pod[kind].([]interface{})
		for _, v := range containers {
			c, _ := v.(map[string]interface{})
			if privileged, _ := nested(c, "securityContext", "privileged").(bool); privileged {
				return errors.New("privileged workloads are outside autonomous configuration policy")
			}
			if caps, _ := nested(c, "securityContext", "capabilities", "add").([]interface{}); len(caps) > 0 {
				return errors.New("additional Linux capabilities are outside autonomous configuration policy")
			}
		}
	}
	return nil
}

var protectedName = regexp.MustCompile(`(?i)(^|[-_.])(checker|load[-_]?gen(erator)?|traffic[-_]?generator|scoreboard|scorer|k6|locust)([-_.]|$)`)

// Never let a recovery worker modify checkers, scoring or traffic generators.
// Operators can explicitly protect additional resources with this label.
func protectedObject(object map[string]interface{}) bool {
	if protectedName.MatchString(textValue(nested(object, "metadata", "name"))) {
		return true
	}
	for _, field := range []string{"labels", "annotations"} {
		values, _ := nested(object, "metadata", field).(map[string]interface{})
		if fmt.Sprint(values["keepalive.ai/protected"]) == "true" {
			return true
		}
		for _, key := range []string{"app", "component", "role", "app.kubernetes.io/name", "app.kubernetes.io/component"} {
			if value, ok := values[key].(string); ok && protectedName.MatchString(value) {
				return true
			}
		}
	}
	return false
}
