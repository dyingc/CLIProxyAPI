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
