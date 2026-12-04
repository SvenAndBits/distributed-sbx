//go:build sandboxvm

package vm

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	microsandbox "github.com/superradcompany/microsandbox/sdk/go"

	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox"
	"github.com/SvenAndBits/distributed-sbx/v2/daemon/sandbox/sandboxtest"
	"github.com/SvenAndBits/distributed-sbx/v2/protocol"
	"github.com/SvenAndBits/distributed-sbx/v2/vault/gcp"
)

// The token the fixture hub mints, and the only credential the fixture registry
// accepts. It is a value this test invents: nothing real is reachable from a
// machine running this suite, and what is under test is the path a pull's
// credential travels, not who signed it.
const registryProofToken = "minted-registry-token-for-the-guest"

// TestGuestDockerPullsWithAMintedRegistryToken is the guest half of an approved
// registry mapping, against a real machine.
//
// A real Docker CLI inside a real microVM pulls a real image from a registry
// that refuses anonymous requests, and every part of the credential path is the
// shipped one: the helper on the read-only guest layer, the link the
// preparation puts on the guest's PATH, the `credHelpers` entry the preparation
// writes into the image user's own Docker config, and the node route the helper
// asks. Only the two ends are fixtures — the hub's minting, which needs Google,
// and the registry, which needs a private repository.
//
// It also asserts the thing an approval is for: the same pull from the same
// guest, with the approval taken away, is refused by the registry rather than
// quietly falling back to an anonymous one.
func TestGuestDockerPullsWithAMintedRegistryToken(t *testing.T) {
	sandboxtest.Require(t)
	archive := os.Getenv(managedImageArchiveEnv)
	if archive == "" {
		t.Fatalf("%s is not set: it names the `docker save` archive of packaging/sandbox-image, which `make sandbox-docker` builds", managedImageArchiveEnv)
	}
	// Generous, because a cold machine installs the runtime and loads the image
	// before anything under test happens, and bounded, so a hung boot fails with
	// what it was doing rather than being killed.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Minute)
	defer cancel()

	registry, registryHost := startProofRegistry(t)
	hub, hubURL := startRegistryTokenHub(t, registryHost)

	m, _ := newManager(t)
	guest, err := LocateGuestImage()
	if err != nil {
		t.Fatal(err)
	}
	m.UseGuestImage(guest)
	if err := m.OpenManagedStorage(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	// A managed boot refuses to provision disks the hub was never told about,
	// so the handler the node installs has to be there before Create.
	m.SetStoragePreparedHandler(func(context.Context, string, uint64, protocol.SandboxStorageObservation) error {
		return nil
	})
	if _, err := microsandbox.Image.Load(ctx, archive, managedImage); err != nil {
		t.Fatalf("loading %s: %v", archive, err)
	}

	// One fixed topic name, so a run killed mid-way leaves a VM the next run
	// takes away rather than one nobody will ever name again.
	const topic = "tpc_guest_registry_pull"
	if err := m.Delete(ctx, topic, 1); err != nil {
		t.Fatalf("clearing a leftover %s: %v", topic, err)
	}
	owns(t, m, topic)

	cpus, memory := 2, 2048
	cfg := &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory}
	cfg.ManagedStorage = &protocol.SandboxStorageCommand{
		Settings: protocol.SandboxDockerSettings{Enabled: true, Capacities: protocol.SandboxStorageCapacities{
			RootBytes: 6 << 30, WorkingBytes: 2 << 30, VolumeBytes: 1 << 30,
		}},
		WorkingIdentity:   protocol.DockerWorkingResourceIdentity(topic, 1),
		VolumeIdentity:    protocol.DockerVolumeResourceIdentity(topic, 1),
		VolumeIncarnation: 1, HostReserveBytes: 1 << 30,
	}
	cfg.ManagedStorageRevision = 1
	// What the hub approved: the registry reaches the guest. The node's own
	// endpoint is an ordinary allowed destination, exactly as it is in
	// production, where the wrapper hands the guest the same address.
	cfg.GuestRegistries = []string{registryHost}
	cfg.Network.Allow = []string{hubURL.Host}

	if err := m.Create(ctx, topic, 1, cfg, noCheckout, nil, nil, nil, nil, nil, protocol.SandboxLogOff); err != nil {
		t.Fatalf("create: %v", err)
	}
	sb, err := m.Sandbox(topic, 1)
	if err != nil {
		t.Fatal(err)
	}

	// The one concession the fixture makes, and the only one: a production
	// registry presents a certificate the guest's trust store already accepts,
	// and this one was minted a moment ago. Docker's own documented mechanism
	// for exactly that, per registry authority, and nothing else in the guest's
	// trust is touched.
	certificates := fmt.Sprintf("/etc/docker/certs.d/%s", registryHost)
	trust, err := managedGuestScript(ctx, sb, fmt.Sprintf(
		"mkdir -p '%s' && printf %%s '%s' | base64 -d > '%s/ca.crt' && echo trusted",
		certificates, base64.StdEncoding.EncodeToString(registry.ca), certificates,
	))
	if err != nil || strings.TrimSpace(trust) != "trusted" {
		t.Fatalf("trusting the fixture registry in the guest: %v: %s", err, trust)
	}

	// Everything the production preparation does for the guest's Docker before
	// it runs the project's setup: the helper's link onto the PATH and the
	// credHelpers entry in the image user's own config. Called here exactly
	// where Fill calls it — ahead of runSetup, not after.
	if err := refreshGuestTools(ctx, sb, cfg, nil); err != nil {
		t.Fatalf("installing the guest tools: %v", err)
	}

	home, err := guestPath(ctx, sb, "~/")
	if err != nil {
		t.Fatalf("resolving the image user's home: %v", err)
	}
	// The pull is a project setup command, run through the product's own setup
	// path: that is the first thing in a preparation that reaches a private
	// registry, and it has to be able to.
	src := Source{WorkDir: home, Env: map[string]string{
		"DISTRIBUTED_ENDPOINT":    hubURL.String(),
		"DISTRIBUTED_VAULT_TOKEN": "vlt_guest_registry_proof",
	}}
	var tail strings.Builder
	pull := func() (string, int) {
		t.Helper()
		tail.Reset()
		setup := &sandbox.Config{Setup: []string{"docker pull " + registryHost + "/proof:latest 2>&1"}}
		err := runSetup(ctx, sb, setup, src, func(progress Progress) { tail.WriteString(progress.Output) })
		if err != nil {
			return err.Error() + tail.String(), 1
		}
		return tail.String(), 0
	}

	// The preconditions the pull rests on: the config names our helper for this
	// authority and nothing else, and root — which is not who pulls — has none.
	config, err := sb.Exec(ctx, "/bin/sh", []string{"-c", "cat \"$HOME/.docker/config.json\""})
	if err != nil || config.ExitCode() != 0 {
		t.Fatalf("reading the image user's Docker config: %v: %s", err, config.Stdout()+config.Stderr())
	}
	var written struct {
		CredHelpers map[string]string `json:"credHelpers"`
	}
	if err := json.Unmarshal([]byte(config.Stdout()), &written); err != nil {
		t.Fatalf("the image user's Docker config is not JSON: %s", config.Stdout())
	}
	if written.CredHelpers[registryHost] != "distributed" || len(written.CredHelpers) != 1 {
		t.Fatalf("credHelpers = %v", written.CredHelpers)
	}
	root, err := managedGuestScript(ctx, sb, `if [ -e /root/.docker/config.json ]; then cat /root/.docker/config.json; else echo none; fi`)
	if err != nil || strings.TrimSpace(root) != "none" {
		t.Fatalf("root was given a Docker credential helper: %v: %s", err, root)
	}

	output, code := pull()
	if code != 0 {
		t.Fatalf("docker pull exited %d: %s", code, output)
	}
	if registry.demanded.Load() == 0 {
		t.Fatalf("the registry served the pull without ever demanding the token: %s", output)
	}
	if registry.authorized.Load() == 0 {
		t.Fatalf("the registry never saw the minted token: %s", output)
	}
	if hub.minted.Load() == 0 {
		t.Fatal("the pull's credential did not come from the node route")
	}

	// The approval is what authorizes the pull. Withdraw it, refresh the guest
	// the way a restart does, and the same pull is refused — not served
	// anonymously, and not served from anything the guest kept.
	cfg.GuestRegistries = nil
	if err := RefreshGuestHarness(ctx, sb, cfg, OpenCodeWork(cfg.Harnesses), false, nil); err != nil {
		t.Fatalf("refreshing the guest after withdrawal: %v", err)
	}
	if config, err = sb.Exec(ctx, "/bin/sh", []string{"-c", "cat \"$HOME/.docker/config.json\""}); err != nil || strings.Contains(config.Stdout(), "credHelpers") {
		t.Fatalf("withdrawal left a credential helper: %v: %s", err, config.Stdout())
	}
	if _, err := managedGuestScript(ctx, sb, "docker image rm "+registryHost+"/proof:latest >/dev/null 2>&1 || true; echo done"); err != nil {
		t.Fatalf("removing the pulled image: %v", err)
	}
	if output, code = pull(); code == 0 {
		t.Fatalf("a withdrawn approval still pulled: %s", output)
	}
	refusal := strings.ToLower(output)
	if !strings.Contains(refusal, "unauthorized") && !strings.Contains(refusal, "authentication required") &&
		!strings.Contains(refusal, "no basic auth credentials") {
		t.Fatalf("the withdrawn pull failed for the wrong reason: %s", output)
	}

	// Exercise the real refresh version gate after the native Docker/OpenCode
	// proof. Only the version-failing executable is a controlled Bash fixture;
	// refresh, the guest helper and error transport remain the shipped paths.
	t.Run("version-failure-redaction", func(t *testing.T) {
		const password = "guest-version-password-must-not-leak"
		probeDir := home + "/version-failure"
		path, err := sb.Shell(ctx, `printf %s "$PATH"`)
		if err != nil || path.ExitCode() != 0 {
			t.Fatalf("read guest PATH: %v", err)
		}
		// Finish the Docker fixture before booting the version fixture. Its
		// environment is fixed at creation, with no live modification involved.
		if err := m.Delete(ctx, topic, 1); err != nil {
			t.Fatalf("delete completed Docker fixture: %v", err)
		}
		versionCfg := &sandbox.Config{ResolvedImage: managedImage, CPUs: &cpus, Memory: &memory}
		options, err := createOptions(versionCfg, noCheckout, "", guest, nil, nil, nil, nil, nil, protocol.SandboxLogOff)
		if err != nil {
			t.Fatal(err)
		}
		options = append(options, microsandbox.WithEnv(map[string]string{"PATH": probeDir + ":" + path.Stdout(), "OPENCODE_PASSWORD": password}))
		name := "version-failure-" + rand.Text()
		versionGuest, err := microsandbox.CreateSandbox(ctx, name, options...)
		if err != nil {
			t.Fatalf("create version failure fixture: %v", err)
		}
		t.Cleanup(func() {
			cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			if err := versionGuest.Stop(cleanup); err != nil {
				t.Errorf("stop version failure fixture: %v", err)
			}
			if err := versionGuest.Close(); err != nil {
				t.Errorf("close version failure fixture: %v", err)
			}
			if err := microsandbox.RemoveSandbox(cleanup, name); err != nil {
				t.Errorf("remove version failure fixture: %v", err)
			}
		})
		script := "#!/bin/bash\n/bin/cat " + shellQuote(probeDir+"/stdout") + "\n/bin/cat " + shellQuote(probeDir+"/stderr") + " >&2\nexit 7\n"
		install := "mkdir -p " + shellQuote(probeDir) + " && printf %s " + shellQuote(base64.StdEncoding.EncodeToString([]byte(script))) + " | base64 -d > " + shellQuote(probeDir+"/opencode") + " && chmod 700 " + shellQuote(probeDir+"/opencode")
		if out, err := versionGuest.Shell(ctx, install); err != nil || out.ExitCode() != 0 {
			t.Fatalf("install version failure fixture: %v", err)
		}
		selected, err := versionGuest.Shell(ctx, `command -v opencode; test "$OPENCODE_PASSWORD" = `+shellQuote(password))
		if err != nil || selected.ExitCode() != 0 || strings.TrimSpace(selected.Stdout()) != probeDir+"/opencode" {
			t.Fatal("version failure fixture did not receive its executable and known password environment")
		}
		for _, size := range []string{"short", "tail-boundary"} {
			t.Run(size, func(t *testing.T) {
				payload := password
				if size == "tail-boundary" {
					payload = strings.Repeat("x", tailBytes*2) + password + strings.Repeat("y", tailBytes-len(password)/2)
				}
				for file, output := range map[string]string{
					"stdout": "unexpected native version response: " + payload + " stdout-end",
					"stderr": "native version loader: permission denied: " + payload + " stderr-end",
				} {
					write := "printf %s " + shellQuote(base64.StdEncoding.EncodeToString([]byte(output))) + " | base64 -d > " + shellQuote(probeDir+"/"+file)
					if out, err := versionGuest.Shell(ctx, write); err != nil || out.ExitCode() != 0 {
						t.Fatalf("write version fixture %s: %v", file, err)
					}
				}
				failed := RefreshGuestHarness(ctx, versionGuest, versionCfg, true, false, nil)
				if failed == nil {
					t.Fatal("refresh accepted a failing native version command")
				}
				if strings.Contains(failed.Error(), password) || strings.Contains(failed.Error(), "must-not-leak") {
					t.Fatal("refresh exposed a known native password or its truncated suffix")
				}
				for _, detail := range []string{"guest opencode --version", "exit status 7", "unexpected native version response", "native version loader: permission denied", "[REDACTED]", "stdout-end", "stderr-end"} {
					if !strings.Contains(failed.Error(), detail) {
						t.Fatalf("refresh failure omitted %q: %v", detail, failed)
					}
				}
			})
		}
	})
}

// proofRegistry is a Docker registry that serves exactly one image and refuses
// every request that does not carry the minted token as Basic credentials —
// which is how Google's Artifact Registry accepts an access token, and so what
// the helper's answer has to work against.
type proofRegistry struct {
	ca []byte
	// demanded counts the requests it refused for want of the token, and
	// authorized the ones that carried it. Both have to move, or a pull that
	// worked proves nothing about what authorized it.
	demanded   atomic.Int64
	authorized atomic.Int64
}

func startProofRegistry(t *testing.T) (*proofRegistry, string) {
	t.Helper()

	layer := gzipped(emptyTar())
	config, err := json.Marshal(map[string]any{
		"architecture": runtime.GOARCH,
		"os":           "linux",
		"config":       map[string]any{},
		"rootfs":       map[string]any{"type": "layers", "diff_ids": []string{blobDigest(emptyTar())}},
	})
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := json.Marshal(map[string]any{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.docker.distribution.manifest.v2+json",
		"config": map[string]any{
			"mediaType": "application/vnd.docker.container.image.v1+json",
			"size":      len(config), "digest": blobDigest(config),
		},
		"layers": []map[string]any{{
			"mediaType": "application/vnd.docker.image.rootfs.diff.tar.gzip",
			"size":      len(layer), "digest": blobDigest(layer),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[string]struct {
		mediaType string
		body      []byte
	}{
		blobDigest(config): {"application/vnd.docker.container.image.v1+json", config},
		blobDigest(layer):  {"application/vnd.docker.image.rootfs.diff.tar.gzip", layer},
	}
	expected := "Basic " + base64.StdEncoding.EncodeToString([]byte("oauth2accesstoken:"+registryProofToken))

	registry := &proofRegistry{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != expected {
			registry.demanded.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="distributed proof registry"`)
			http.Error(w, "unauthorized: authentication required", http.StatusUnauthorized)
			return
		}
		registry.authorized.Add(1)
		w.Header().Set("Docker-Distribution-Api-Version", "registry/2.0")
		path := strings.TrimPrefix(r.URL.Path, "/v2/")
		switch {
		case path == "":
			w.WriteHeader(http.StatusOK)
		case strings.HasPrefix(path, "proof/manifests/"):
			w.Header().Set("Content-Type", "application/vnd.docker.distribution.manifest.v2+json")
			w.Header().Set("Docker-Content-Digest", blobDigest(manifest))
			w.Header().Set("Content-Length", fmt.Sprint(len(manifest)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(manifest)
		case strings.HasPrefix(path, "proof/blobs/"):
			found, ok := blobs[strings.TrimPrefix(path, "proof/blobs/")]
			if !ok {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", found.mediaType)
			w.Header().Set("Content-Length", fmt.Sprint(len(found.body)))
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusOK)
				return
			}
			_, _ = w.Write(found.body)
		default:
			http.NotFound(w, r)
		}
	})

	certificate, ca := aliasCertificate(t, "distributed-sbx proof registry CA")
	registry.ca = ca
	server := httptest.NewUnstartedServer(handler)
	server.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)

	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "https://"))
	if err != nil {
		t.Fatal(err)
	}
	return registry, RuntimeHostAlias + ":" + port
}

// registryTokenHub is the node's guest-facing registry route, on this machine:
// the helper's own client is the half under test, so what answers it only has
// to be the contract the node serves — one approved authority, one token.
type registryTokenHub struct{ minted atomic.Int64 }

func startRegistryTokenHub(t *testing.T, host string) (*registryTokenHub, *url.URL) {
	t.Helper()

	hub := &registryTokenHub{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/vault/registry-token" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer vlt_guest_registry_proof" {
			http.Error(w, `{"error":"no bearer"}`, http.StatusUnauthorized)
			return
		}
		var asked struct {
			Host string `json:"host"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil || asked.Host != host {
			http.Error(w, `{"error":"no such approved mapping"}`, http.StatusForbidden)
			return
		}
		hub.minted.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(gcp.Token{
			AccessToken: registryProofToken, ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)

	endpoint, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	// The guest reaches this machine by the runtime's alias, never by the
	// loopback address the listener was given.
	_, port, err := net.SplitHostPort(endpoint.Host)
	if err != nil {
		t.Fatal(err)
	}
	endpoint.Host = RuntimeHostAlias + ":" + port
	return hub, endpoint
}

func emptyTar() []byte { return make([]byte, 1024) }

func gzipped(body []byte) []byte {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(body); err != nil {
		panic(err)
	}
	if err := writer.Close(); err != nil {
		panic(err)
	}
	return buffer.Bytes()
}

func blobDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// aliasCertificate is a fixture CA and a leaf for the runtime's host alias, the
// name the guest reaches this machine by.
func aliasCertificate(t *testing.T, authority string) (tls.Certificate, []byte) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber: caSerial, Subject: pkix.Name{CommonName: authority},
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leafSerial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: leafSerial, Subject: pkix.Name{CommonName: RuntimeHostAlias},
		DNSNames: []string{RuntimeHostAlias}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := tls.X509KeyPair(
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}),
	)
	if err != nil {
		t.Fatal(err)
	}
	return certificate, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
}
