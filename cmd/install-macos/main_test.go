package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

func TestInstallRotatesOwnedKeyAndRollsBack(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "build")
	initial := filepath.Join(root, "source.yaml")
	write := func(path, value string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	write(initial, "server: {host: 127.0.0.1, port: 8317}\naccess: {api-keys: [your-api-key-1, manual]}\noauth: {auth-dir: /example/auth}\n")
	write(binary, "first binary")
	var calls []string
	var key string
	loaded := false
	var checkErr error
	in := installer{
		dir:   filepath.Join(root, "Application Support & CLIProxyAPI"),
		plist: filepath.Join(root, "LaunchAgents", label+".plist"),
		launch: func(args ...string) error {
			switch args[0] {
			case "print":
				if !loaded {
					return errors.New("unloaded")
				}
			case "bootout", "bootstrap":
				calls = append(calls, args[0])
				loaded = args[0] == "bootstrap"
			default:
				t.Fatalf("unexpected launchctl call: %v", args)
			}
			return nil
		},
		check: func(url, candidate string) error {
			if url != "http://127.0.0.1:8317/v1/models" || !loaded || len(candidate) != 68 {
				t.Fatal("invalid readiness probe")
			}
			key = candidate
			return checkErr
		},
		validatePlist: func(path string) error {
			if runtime.GOOS != "darwin" {
				return nil
			}
			out, err := exec.Command("/usr/bin/plutil", "-lint", path).CombinedOutput()
			if err != nil {
				t.Fatalf("invalid plist: %s", out)
			}
			return nil
		},
	}
	configPath := filepath.Join(in.dir, "config.yaml")
	statePath := filepath.Join(in.dir, "managed-key.sha256")
	binPath := filepath.Join(in.dir, "cli-proxy-api")
	assertConfig := func(wantKey string) {
		t.Helper()
		cfg, err := config.ParseConfigBytes([]byte(read(configPath)))
		if err != nil || !reflect.DeepEqual(cfg.APIKeys, []string{"manual", wantKey}) || cfg.AuthDir != "/example/auth" {
			t.Fatal("installed config lost settings or has the wrong client keys")
		}
		info, err := os.Stat(configPath)
		if err != nil || info.Mode().Perm() != 0600 || strings.TrimSpace(read(statePath)) != keyDigest(wantKey) {
			t.Fatal("unexpected config permissions or managed key state")
		}
	}

	if err := in.install("gui/501", binary, initial); err != nil {
		t.Fatal(err)
	}
	first := key
	assertConfig(first)
	if read(initial) == read(configPath) || !strings.Contains(read(in.plist), "Support &amp; CLIProxyAPI") {
		t.Fatal("initial source should be copied, and plist paths must be XML escaped")
	}

	write(binary, "second binary")
	if err := in.install("gui/501", binary, ""); err != nil {
		t.Fatal(err)
	}
	second := key
	if first == second || read(binPath) != "second binary" {
		t.Fatal("update did not rotate the key and replace the binary")
	}
	assertConfig(second)
	previousPlist := read(in.plist)
	previousConfig := read(configPath)
	write(binary, "failed binary")
	checkErr = errors.New("simulated readiness failure")
	if err := in.install("gui/501", binary, ""); !errors.Is(err, checkErr) {
		t.Fatalf("expected readiness failure, got %v", err)
	}
	if !loaded || read(binPath) != "second binary" || read(in.plist) != previousPlist || read(configPath) != previousConfig {
		t.Fatal("failed update did not restore the previous installation")
	}
	assertConfig(second)
	if want := []string{"bootstrap", "bootout", "bootstrap", "bootout", "bootstrap", "bootout", "bootstrap"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("launchctl calls = %v, want %v", calls, want)
	}
}

func TestRotateDefaultConfigBindsLoopback(t *testing.T) {
	data, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	next, err := rotateConfig(data, "", "generated", true)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := config.ParseConfigBytes(next)
	if err != nil || cfg.Host != "127.0.0.1" || !reflect.DeepEqual(cfg.APIKeys, []string{"generated"}) {
		t.Fatal("default install must bind only to loopback and remove example keys")
	}
}

func TestReadinessChecksAuthentication(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/v1/models" || req.Header.Get("Authorization") != "Bearer new-key" {
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer server.Close()
	if err := waitForProxy(server.URL+"/v1/models", "new-key"); err != nil {
		t.Fatal(err)
	}
}

func TestRestartUsesInstalledKeyAndAddress(t *testing.T) {
	const domain = "gui/501"
	const managedKey = "cpa-managed-key"
	const configYAML = "server: {host: '::1', port: 8316}\naccess: {api-keys: [another-key, " + managedKey + "]}\n"
	for _, tc := range []struct {
		name   string
		loaded bool
	}{
		{name: "loaded service", loaded: true},
		{name: "unloaded service"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.yaml")
			statePath := filepath.Join(dir, "managed-key.sha256")
			state := keyDigest(managedKey) + "\n"
			for path, data := range map[string]string{configPath: configYAML, statePath: state} {
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var calls [][]string
			checked := false
			in := installer{
				dir:   dir,
				plist: filepath.Join(dir, label+".plist"),
				launch: func(args ...string) error {
					calls = append(calls, args)
					if args[0] == "print" && !tc.loaded {
						return errors.New("unloaded")
					}
					return nil
				},
				check: func(endpoint, key string) error {
					checked = true
					if endpoint != "http://[::1]:8316/v1/models" || key != managedKey {
						t.Fatal("readiness check did not use the installed address and managed key")
					}
					return nil
				},
			}
			info, err := in.restart(domain, false)
			if err != nil || !checked || info.baseURL != "http://[::1]:8316/v1" || info.key != managedKey {
				t.Fatalf("restart returned URL %q, %v; readiness checked: %v", info.baseURL, err, checked)
			}
			target := domain + "/" + label
			want := [][]string{{"print", target}, {"kickstart", "-k", target}}
			if !tc.loaded {
				want[1] = []string{"bootstrap", domain, in.plist}
			}
			if !reflect.DeepEqual(calls, want) {
				t.Fatalf("launchctl calls = %v, want %v", calls, want)
			}
			for path, want := range map[string]string{configPath: configYAML, statePath: state} {
				if got, err := os.ReadFile(path); err != nil || string(got) != want {
					t.Fatal("restart changed the installed configuration or key state")
				}
			}
		})
	}
}

func TestRestartRotatesManagedKeyAndRollsBackOnFailure(t *testing.T) {
	const domain = "gui/501"
	const oldKey = "old-managed-key"
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	statePath := filepath.Join(dir, "managed-key.sha256")
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(configPath, "server: {host: 127.0.0.1, port: 8317}\naccess: {api-keys: [manual, "+oldKey+"]}\n")
	write(statePath, keyDigest(oldKey)+"\n")
	loaded := true
	var calls []string
	var readinessErr error
	in := installer{
		dir:   dir,
		plist: filepath.Join(dir, label+".plist"),
		launch: func(args ...string) error {
			switch args[0] {
			case "print":
				if !loaded {
					return errors.New("unloaded")
				}
			case "bootout", "bootstrap":
				calls = append(calls, args[0])
				loaded = args[0] == "bootstrap"
			default:
				t.Fatalf("unexpected launchctl call: %v", args)
			}
			return nil
		},
		check: func(endpoint, key string) error {
			cfg, err := config.ParseConfigBytes([]byte(read(configPath)))
			if !loaded || endpoint != "http://127.0.0.1:8317/v1/models" ||
				!strings.HasPrefix(key, "cpa-") || len(key) != 68 ||
				err != nil || !reflect.DeepEqual(cfg.APIKeys, []string{"manual", key}) ||
				read(statePath) != keyDigest(key)+"\n" {
				t.Fatal("rotation did not stage the new managed key and preserve manual keys")
			}
			return readinessErr
		},
	}

	info, err := in.restart(domain, true)
	if err != nil || info.baseURL != "http://127.0.0.1:8317/v1" || read(statePath) != keyDigest(info.key)+"\n" {
		t.Fatalf("unexpected rotation result for URL %q: %v", info.baseURL, err)
	}
	previousConfig, previousState := read(configPath), read(statePath)
	readinessErr = errors.New("simulated readiness failure")
	failed, err := in.restart(domain, true)
	if !errors.Is(err, readinessErr) || failed != (restartInfo{}) {
		t.Fatalf("failed rotation must return an error and no key: %v", err)
	}
	if !loaded || read(configPath) != previousConfig || read(statePath) != previousState {
		t.Fatal("failed rotation did not restore the last working configuration and key")
	}
	if want := []string{"bootout", "bootstrap", "bootout", "bootstrap", "bootout", "bootstrap"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("launchctl calls = %v, want %v", calls, want)
	}
}
