package ssh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/akmatori/mcp-gateway/internal/database"
	gossh "golang.org/x/crypto/ssh"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func generatedHostPin(t *testing.T) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := gossh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return string(gossh.MarshalAuthorizedKey(key))
}

func TestStrictSSHRejectsWrongPinnedKey(t *testing.T) {
	addr, clientKey := startTestSSHServer(t)
	address, portString, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portString)
	// Decode the API representation: this also catches dropped host_key fields.
	data, _ := json.Marshal(map[string]any{"hostname": "fixture", "address": address, "port": port, "user": "fixture-user", "host_key": generatedHostPin(t)})
	var host SSHHostConfig
	if err := json.Unmarshal(data, &host); err != nil {
		t.Fatal(err)
	}
	tool := NewSSHTool(log.New(io.Discard, "", 0))
	client, err := tool.connectDirect(context.Background(), &host, &SSHConfig{
		KnownHostsPolicy: "strict", ConnectionTimeout: 2,
		Keys: map[string]*SSHKey{"fixture": {ID: "fixture", PrivateKey: clientKey, IsDefault: true}}, DefaultKeyID: "fixture",
	})
	if client != nil {
		client.Close()
	}
	if err == nil {
		t.Fatal("strict mode accepted a server with a different host key")
	}
}

func TestHostKeyPolicyRequiresExactlyOnePinnedPublicKey(t *testing.T) {
	validPin := generatedHostPin(t)
	presented, _, _, _, err := gossh.ParseAuthorizedKey([]byte(validPin))
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, policy, pin string
		wantErr           bool
	}{
		{"strict matching", "strict", validPin, false},
		{"strict missing", "strict", "", true},
		{"strict malformed", "strict", "accidentally-pasted-private-credential", true},
		{"strict multiple", "strict", validPin + validPin, true},
		{"strict authorized options", "strict", `no-pty ` + validPin, true},
		{"unknown policy", "unrecognized", validPin, true},
		{"explicit ignore compatibility", "ignore", "", false},
		{"legacy auto add compatibility", "auto_add", "", false},
		{"legacy empty compatibility", "", "", false},
		{"auto add pin enforced", "auto_add", validPin, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			callback, err := hostKeyCallback(test.policy, test.pin)
			if (err != nil) != test.wantErr {
				t.Fatalf("policy error = %v", err)
			}
			if err != nil {
				if strings.Contains(err.Error(), "accidentally-pasted-private-credential") {
					t.Fatal("invalid configuration echoed credentials")
				}
				return
			}
			if err := callback("fixture", nil, presented); err != nil {
				t.Fatalf("matching host key rejected: %v", err)
			}
			if test.pin != "" {
				wrong, _, _, _, _ := gossh.ParseAuthorizedKey([]byte(generatedHostPin(t)))
				if err := callback("fixture", nil, wrong); err == nil {
					t.Fatal("configured pin ignored")
				}
			}
		})
	}
}

func TestGetConfigRetainsTargetAndJumphostPins(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	previous := database.DB
	database.DB = db
	t.Cleanup(func() { database.DB = previous })
	if err := db.AutoMigrate(&database.ToolType{}, &database.ToolInstance{}); err != nil {
		t.Fatal(err)
	}
	typeRow := database.ToolType{Name: "ssh"}
	if err := db.Create(&typeRow).Error; err != nil {
		t.Fatal(err)
	}
	targetPin, bastionPin := generatedHostPin(t), generatedHostPin(t)
	instance := database.ToolInstance{ToolTypeID: typeRow.ID, Name: "fixture", LogicalName: "fixture", Enabled: true, Settings: database.JSONB{
		"ssh_known_hosts_policy": "strict",
		"ssh_hosts":              []any{map[string]any{"hostname": "fixture", "address": "127.0.0.1", "user": "target-user", "key_id": "unchanged-key-id", "host_key": targetPin, "jumphost_address": "127.0.0.2", "jumphost_user": "bastion-user", "jumphost_host_key": bastionPin}},
	}}
	if err := db.Create(&instance).Error; err != nil {
		t.Fatal(err)
	}
	config, err := NewSSHTool(log.New(io.Discard, "", 0)).getConfig(context.Background(), "", &instance.ID)
	if err != nil {
		t.Fatal(err)
	}
	if config.KnownHostsPolicy != "strict" || len(config.Hosts) != 1 {
		t.Fatal("strict host configuration lost")
	}
	h := config.Hosts[0]
	if h.HostKey != targetPin || h.JumphostHostKey != bastionPin || h.User != "target-user" || h.JumphostUser != "bastion-user" || h.KeyID != "unchanged-key-id" {
		t.Fatal("host pin or existing credential selection fields changed")
	}
}

func TestStrictSSHRejectsUnpinnedAdhocTarget(t *testing.T) {
	tool := NewSSHTool(log.New(io.Discard, "", 0))
	config := &SSHConfig{KnownHostsPolicy: "strict", AllowAdhocConnections: true, AdhocDefaultUser: "fixture-user", AdhocDefaultPort: 22}
	hosts, err := tool.resolveTargetHosts([]string{"unconfigured.invalid"}, config)
	if err != nil || len(hosts) != 1 {
		t.Fatal("could not resolve ad-hoc fixture")
	}
	client, err := tool.connect(context.Background(), &hosts[0], config)
	if client != nil {
		client.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "requires a pinned") {
		t.Fatal("strict ad-hoc target did not fail closed on missing pin")
	}
}

// startPinnedFixture is a real loopback SSH server. When allowedTarget is set,
// it supports only direct-tcpip forwarding to that other test fixture.
func startPinnedFixture(t *testing.T, clientPublic gossh.PublicKey, allowedTarget string) (string, string, <-chan string) {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &gossh.ServerConfig{PublicKeyCallback: func(_ gossh.ConnMetadata, key gossh.PublicKey) (*gossh.Permissions, error) {
		if !bytes.Equal(key.Marshal(), clientPublic.Marshal()) {
			return nil, fmt.Errorf("fixture authentication rejected")
		}
		return nil, nil
	}}
	serverConfig.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	users := make(chan string, 16)
	var mu sync.Mutex
	var accepted []net.Conn
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range accepted {
			conn.Close()
		}
	})
	go func() {
		for {
			nc, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			accepted = append(accepted, nc)
			mu.Unlock()
			go func() {
				defer nc.Close()
				conn, channels, requests, err := gossh.NewServerConn(nc, serverConfig)
				if err != nil {
					return
				}
				defer conn.Close()
				users <- conn.User()
				go gossh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "direct-tcpip" || allowedTarget == "" {
						channel.Reject(gossh.Prohibited, "fixture channel denied")
						continue
					}
					var request struct {
						Address       string
						Port          uint32
						OriginAddress string
						OriginPort    uint32
					}
					if err := gossh.Unmarshal(channel.ExtraData(), &request); err != nil || net.JoinHostPort(request.Address, strconv.Itoa(int(request.Port))) != allowedTarget {
						channel.Reject(gossh.Prohibited, "fixture destination denied")
						continue
					}
					target, err := net.DialTimeout("tcp", allowedTarget, time.Second)
					if err != nil {
						channel.Reject(gossh.ConnectionFailed, "fixture unavailable")
						continue
					}
					ch, reqs, err := channel.Accept()
					if err != nil {
						target.Close()
						continue
					}
					go gossh.DiscardRequests(reqs)
					go func() {
						defer ch.Close()
						defer target.Close()
						go func() { io.Copy(ch, target); ch.Close() }()
						io.Copy(target, ch)
					}()
				}
			}()
		}
	}()
	return listener.Addr().String(), string(gossh.MarshalAuthorizedKey(signer.PublicKey())), users
}

func TestStrictSSHVerifiesBastionAndTargetIndependently(t *testing.T) {
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := gossh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := gossh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	clientKey := string(pem.EncodeToMemory(block))
	for _, test := range []struct {
		name                                                 string
		badTarget, badBastion, missingTarget, missingBastion bool
	}{
		{name: "both pins match"}, {name: "wrong target", badTarget: true}, {name: "wrong bastion", badBastion: true}, {name: "missing target", missingTarget: true}, {name: "missing bastion", missingBastion: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			targetAddr, targetPin, targetUsers := startPinnedFixture(t, clientSigner.PublicKey(), "")
			bastionAddr, bastionPin, bastionUsers := startPinnedFixture(t, clientSigner.PublicKey(), targetAddr)
			targetHost, targetPortString, _ := net.SplitHostPort(targetAddr)
			targetPort, _ := strconv.Atoi(targetPortString)
			bastionHost, bastionPortString, _ := net.SplitHostPort(bastionAddr)
			bastionPort, _ := strconv.Atoi(bastionPortString)
			if test.badTarget {
				targetPin = generatedHostPin(t)
			}
			if test.badBastion {
				bastionPin = generatedHostPin(t)
			}
			if test.missingTarget {
				targetPin = ""
			}
			if test.missingBastion {
				bastionPin = ""
			}
			host := &SSHHostConfig{Hostname: "target", Address: targetHost, Port: targetPort, User: "target-user", HostKey: targetPin, JumphostAddress: bastionHost, JumphostPort: bastionPort, JumphostUser: "bastion-user", JumphostHostKey: bastionPin}
			client, err := NewSSHTool(log.New(io.Discard, "", 0)).connect(context.Background(), host, &SSHConfig{KnownHostsPolicy: "strict", ConnectionTimeout: 2, Keys: map[string]*SSHKey{"client": {ID: "client", PrivateKey: clientKey}}, DefaultKeyID: "client"})
			if client != nil {
				client.Close()
			}
			wantErr := test.badTarget || test.badBastion || test.missingTarget || test.missingBastion
			if (err != nil) != wantErr {
				t.Fatalf("connection error = %v", err)
			}
			if !wantErr {
				for _, check := range []struct {
					users <-chan string
					want  string
				}{{targetUsers, "target-user"}, {bastionUsers, "bastion-user"}} {
					select {
					case user := <-check.users:
						if user != check.want {
							t.Fatalf("authentication user changed: %q", user)
						}
					case <-time.After(time.Second):
						t.Fatal("expected SSH authentication not completed")
					}
				}
			}
		})
	}
}

func TestStrictSSHLocalLab(t *testing.T) {
	path := os.Getenv("KEEPALIVE_TEST_SSH_CONNECTOR")
	if path == "" {
		t.Skip("set KEEPALIVE_TEST_SSH_CONNECTOR to the isolated local lab connector JSON")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("local lab connector unavailable")
	}
	var lab struct {
		Host       string `json:"host"`
		Endpoint   string `json:"host_endpoint"`
		User       string `json:"username"`
		PrivateKey string `json:"private_key"`
		HostKey    string `json:"host_key"`
	}
	if err := json.Unmarshal(data, &lab); err != nil {
		t.Fatal("invalid local lab connector")
	}
	if lab.Host != "keepalive-p0-ssh" || lab.Endpoint != "127.0.0.1:18022" {
		t.Fatal("refusing SSH integration test outside the named loopback lab")
	}
	host := &SSHHostConfig{Hostname: lab.Host, Address: "127.0.0.1", Port: 18022, User: lab.User, HostKey: lab.HostKey}
	config := &SSHConfig{KnownHostsPolicy: "strict", ConnectionTimeout: 3, Keys: map[string]*SSHKey{"lab": {ID: "lab", PrivateKey: lab.PrivateKey}}, DefaultKeyID: "lab"}
	tool := NewSSHTool(log.New(io.Discard, "", 0))
	client, err := tool.connect(context.Background(), host, config)
	if err != nil {
		t.Fatalf("pinned local lab SSH connection failed: %v", err)
	}
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	output, err := session.Output("uname -s")
	if err != nil || strings.TrimSpace(string(output)) != "Linux" {
		t.Fatal("local lab read command failed")
	}
	host.HostKey = generatedHostPin(t)
	wrongClient, err := tool.connect(context.Background(), host, config)
	if wrongClient != nil {
		wrongClient.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatal("local lab accepted an invalid host pin")
	}
}
