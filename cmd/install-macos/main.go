// Command install-macos manages the CLIProxyAPI LaunchAgent for the current macOS user.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"gopkg.in/yaml.v3"
)

const label = "com.cliproxyapi.server"

type installer struct {
	dir, plist    string
	launch        func(...string) error
	check         func(string, string) error
	validatePlist func(string) error
}

func main() {
	binary := flag.String("binary", "", "path to the compiled server")
	initial := flag.String("config", "", "initial configuration file")
	restart := flag.Bool("restart", false, "restart the installed LaunchAgent")
	rotateKey := flag.Bool("rotate-key", false, "replace the managed API key while restarting")
	flag.Parse()
	if err := run(*binary, *initial, *restart, *rotateKey); err != nil {
		fmt.Fprintln(os.Stderr, "CLIProxyAPI:", err)
		os.Exit(1)
	}
}

func run(binary, initial string, restart, rotateKey bool) error {
	if runtime.GOOS != "darwin" || os.Getuid() <= 0 {
		return errors.New("run as a regular macOS user")
	}
	if flag.NArg() != 0 || (!restart && (binary == "" || rotateKey)) || (restart && (binary != "" || initial != "")) {
		return errors.New("use ./install.sh to install or update, or ./restart.sh to restart")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	domain := "gui/" + strconv.Itoa(os.Getuid())
	in := installer{
		dir:   filepath.Join(home, "Library", "Application Support", "CLIProxyAPI"),
		plist: filepath.Join(home, "Library", "LaunchAgents", label+".plist"),
		launch: func(args ...string) error {
			output, err := exec.Command("/bin/launchctl", args...).CombinedOutput()
			if err != nil && args[0] != "print" && len(output) != 0 {
				return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(output)))
			}
			return err
		},
		check: waitForProxy,
		validatePlist: func(path string) error {
			return exec.Command("/usr/bin/plutil", "-lint", path).Run()
		},
	}
	if err := in.launch("print", domain); err != nil {
		return fmt.Errorf("launchd GUI session %s is unavailable; run from a logged-in macOS session: %w", domain, err)
	}
	if restart {
		info, errRestart := in.restart(domain, rotateKey)
		if errRestart != nil {
			return errRestart
		}
		fmt.Printf("Base URL: %s\nAPI key: %s\nAPI key file: %s (access.api-keys)\n", info.baseURL, info.key, filepath.Join(in.dir, "config.yaml"))
		return nil
	}
	if err := in.install(domain, binary, initial); err != nil {
		return err
	}
	fmt.Printf("CLIProxyAPI is running. Read the new client API key from %s\n", filepath.Join(in.dir, "config.yaml"))
	return nil
}

func (in installer) lock() (*flock.Flock, error) {
	lock := flock.New(filepath.Join(in.dir, ".install-lock"), flock.SetPermissions(0600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, fmt.Errorf("acquire service lock: %w", err)
	}
	if !locked {
		return nil, errors.New("another install or restart is in progress")
	}
	return lock, nil
}

func closeLock(lock *flock.Flock) {
	if err := lock.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "Close service lock:", err)
	}
}

type restartInfo struct {
	baseURL, key string
}

func (in installer) restart(domain string, rotateKey bool) (restartInfo, error) {
	lock, err := in.lock()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return restartInfo{}, errors.New("CLIProxyAPI is not installed; run ./install.sh first")
		}
		return restartInfo{}, err
	}
	defer closeLock(lock)

	configPath := filepath.Join(in.dir, "config.yaml")
	statePath := filepath.Join(in.dir, "managed-key.sha256")
	data, err := os.ReadFile(configPath)
	if err != nil {
		return restartInfo{}, fmt.Errorf("read installed config: %w", err)
	}
	cfg, err := config.ParseConfigBytes(data)
	if err != nil {
		return restartInfo{}, errors.New("the installed configuration failed server validation")
	}
	state, err := os.ReadFile(statePath)
	if err != nil {
		return restartInfo{}, fmt.Errorf("read managed key state: %w", err)
	}
	digest := strings.TrimSpace(string(state))
	var key string
	for _, candidate := range cfg.APIKeys {
		if keyDigest(candidate) == digest {
			key = candidate
			break
		}
	}
	if key == "" {
		return restartInfo{}, errors.New("the installed configuration does not contain the managed API key")
	}
	if rotateKey {
		newKey, errGenerate := generateKey()
		if errGenerate != nil {
			return restartInfo{}, errGenerate
		}
		next, errRotate := rotateConfig(data, digest, newKey, false)
		if errRotate != nil {
			return restartInfo{}, errRotate
		}
		endpoint, errEndpoint := readinessEndpoint(next, newKey)
		if errEndpoint != nil {
			return restartInfo{}, errEndpoint
		}
		loaded := in.launch("print", domain+"/"+label) == nil
		files := []serviceFile{
			{configPath, 0600, bytes.NewReader(next)},
			{statePath, 0600, strings.NewReader(keyDigest(newKey) + "\n")},
		}
		if errUpdate := in.updateService(domain, loaded, files, endpoint, newKey); errUpdate != nil {
			return restartInfo{}, errUpdate
		}
		return restartInfo{baseURL: strings.TrimSuffix(endpoint, "/models"), key: newKey}, nil
	}
	endpoint, err := proxyEndpoint(cfg)
	if err != nil {
		return restartInfo{}, err
	}

	target := domain + "/" + label
	if in.launch("print", target) == nil {
		if err := in.launch("kickstart", "-k", target); err != nil {
			return restartInfo{}, fmt.Errorf("restart LaunchAgent: %w", err)
		}
	} else if err := in.launch("bootstrap", domain, in.plist); err != nil {
		return restartInfo{}, fmt.Errorf("start installed LaunchAgent: %w", err)
	}
	if err := in.check(endpoint, key); err != nil {
		return restartInfo{}, err
	}
	return restartInfo{baseURL: strings.TrimSuffix(endpoint, "/models"), key: key}, nil
}

func (in installer) install(domain, binary, initial string) error {
	if err := os.MkdirAll(in.dir, 0700); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(in.plist), 0700); err != nil {
		return err
	}
	lock, errLock := in.lock()
	if errLock != nil {
		return errLock
	}
	defer closeLock(lock)

	configPath := filepath.Join(in.dir, "config.yaml")
	statePath := filepath.Join(in.dir, "managed-key.sha256")
	target := domain + "/" + label
	loaded := in.launch("print", target) == nil
	current, err := os.ReadFile(configPath)
	existing := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var digest string
	if existing {
		if initial != "" {
			return errors.New("--config is only accepted on first install; edit the installed config to change settings")
		}
		state, errRead := os.ReadFile(statePath)
		if errRead != nil {
			return fmt.Errorf("read managed key state: %w", errRead)
		}
		digest = strings.TrimSpace(string(state))
		decoded, errDecode := hex.DecodeString(digest)
		if errDecode != nil || len(decoded) != sha256.Size {
			return errors.New("invalid managed key state")
		}
	} else {
		if loaded {
			return errors.New("a LaunchAgent with this label exists without an installed configuration")
		}
		if _, errStat := os.Lstat(in.plist); !errors.Is(errStat, os.ErrNotExist) {
			return fmt.Errorf("refusing to replace an unmanaged LaunchAgent plist at %s", in.plist)
		}
		configSource := initial
		if configSource == "" {
			configSource = "config.example.yaml"
		}
		current, err = os.ReadFile(configSource)
		if err != nil {
			return fmt.Errorf("read initial config: %w", err)
		}
	}

	key, err := generateKey()
	if err != nil {
		return err
	}
	next, err := rotateConfig(current, digest, key, !existing && initial == "")
	if err != nil {
		return err
	}
	endpoint, err := readinessEndpoint(next, key)
	if err != nil {
		return err
	}
	binPath := filepath.Join(in.dir, "cli-proxy-api")
	bin, err := os.Open(binary)
	if err != nil {
		return err
	}
	defer bin.Close()

	return in.updateService(domain, loaded, []serviceFile{
		{binPath, 0700, bin},
		{configPath, 0600, bytes.NewReader(next)},
		{statePath, 0600, strings.NewReader(keyDigest(key) + "\n")},
		{in.plist, 0600, strings.NewReader(launchPlist(binPath, configPath, in.dir))},
	}, endpoint, key)
}

type serviceFile struct {
	path string
	mode os.FileMode
	data io.Reader
}

func (in installer) updateService(domain string, loaded bool, inputs []serviceFile, endpoint, key string) error {
	target := domain + "/" + label
	var staged []*change
	defer func() {
		for _, item := range staged {
			item.cleanup()
		}
	}()
	for _, item := range inputs {
		c, errStage := stage(item.path, item.mode, item.data)
		if errStage != nil {
			return fmt.Errorf("stage %s: %w", item.path, errStage)
		}
		staged = append(staged, c)
		if item.path == in.plist && in.validatePlist != nil {
			if errValidate := in.validatePlist(c.temp); errValidate != nil {
				return fmt.Errorf("validate LaunchAgent plist: %w", errValidate)
			}
		}
	}
	if loaded {
		if errStop := in.launch("bootout", target); errStop != nil {
			return fmt.Errorf("stop existing LaunchAgent: %w", errStop)
		}
	}
	attemptedStart := false
	rollback := func(cause error) error {
		var errs []error
		if attemptedStart && in.launch("print", target) == nil {
			if errStop := in.launch("bootout", target); errStop != nil {
				errs = append(errs, fmt.Errorf("stop replacement LaunchAgent: %w", errStop))
			}
		}
		for i := len(staged) - 1; i >= 0; i-- {
			if errRestore := staged[i].restore(); errRestore != nil {
				errs = append(errs, fmt.Errorf("restore %s: %w", staged[i].path, errRestore))
			}
		}
		if loaded {
			if errRestart := in.launch("bootstrap", domain, in.plist); errRestart != nil {
				errs = append(errs, fmt.Errorf("restart previous LaunchAgent: %w", errRestart))
			}
		}
		return errors.Join(append([]error{cause}, errs...)...)
	}
	for _, item := range staged {
		if errApply := item.apply(); errApply != nil {
			return rollback(fmt.Errorf("install %s: %w", item.path, errApply))
		}
	}
	attemptedStart = true
	if errStart := in.launch("bootstrap", domain, in.plist); errStart != nil {
		return rollback(fmt.Errorf("register LaunchAgent: %w", errStart))
	}
	if errCheck := in.check(endpoint, key); errCheck != nil {
		return rollback(errCheck)
	}
	return nil
}

func generateKey() (string, error) {
	var entropy [32]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return "", fmt.Errorf("generate proxy API key: %w", err)
	}
	return "cpa-" + hex.EncodeToString(entropy[:]), nil
}

func keyDigest(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func mapValue(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func ensureMapValue(node *yaml.Node, key string, kind yaml.Kind, tag string) *yaml.Node {
	if value := mapValue(node, key); value != nil {
		return value
	}
	value := &yaml.Node{Kind: kind, Tag: tag}
	node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, value)
	return value
}

func rotateConfig(data []byte, digest, key string, localDefault bool) ([]byte, error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, errors.New("initial or installed config must be a YAML mapping")
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, errors.New("expected a single YAML configuration document")
	}
	root := doc.Content[0]
	access := mapValue(root, "access")
	var keys *yaml.Node
	if access != nil {
		if access.Kind != yaml.MappingNode {
			return nil, errors.New("access must be a YAML mapping")
		}
		keys = mapValue(access, "api-keys")
	}
	if keys == nil {
		keys = mapValue(root, "api-keys")
	}
	if keys == nil {
		if access == nil {
			access = ensureMapValue(root, "access", yaml.MappingNode, "!!map")
		}
		keys = ensureMapValue(access, "api-keys", yaml.SequenceNode, "!!seq")
	}
	if keys.Kind != yaml.SequenceNode && keys.Tag != "!!null" {
		return nil, errors.New("api-keys must be a YAML sequence")
	}
	var kept []*yaml.Node
	for _, old := range keys.Content {
		if old.Kind != yaml.ScalarNode || old.Tag != "!!str" {
			return nil, errors.New("api-keys must contain strings")
		}
		if (digest != "" && keyDigest(strings.TrimSpace(old.Value)) == digest) ||
			(digest == "" && (old.Value == "your-api-key-1" || old.Value == "your-api-key-2" || old.Value == "your-api-key-3")) {
			continue
		}
		kept = append(kept, old)
	}
	keys.Kind, keys.Tag, keys.Value = yaml.SequenceNode, "!!seq", ""
	keys.Content = append(kept, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key})
	if localDefault {
		server := ensureMapValue(root, "server", yaml.MappingNode, "!!map")
		if server.Kind != yaml.MappingNode {
			return nil, errors.New("server must be a YAML mapping")
		}
		host := ensureMapValue(server, "host", yaml.ScalarNode, "!!str")
		host.Value = "127.0.0.1"
	}
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, errors.New("cannot encode updated YAML configuration")
	}
	if err := enc.Close(); err != nil {
		return nil, errors.New("cannot finalize updated YAML configuration")
	}
	return out.Bytes(), nil
}

func readinessEndpoint(data []byte, key string) (string, error) {
	cfg, err := config.ParseConfigBytes(data)
	if err != nil {
		return "", errors.New("the updated configuration failed server validation")
	}
	if !slices.Contains(cfg.APIKeys, key) {
		return "", errors.New("the updated configuration does not activate the generated API key")
	}
	return proxyEndpoint(cfg)
}

func proxyEndpoint(cfg *config.Config) (string, error) {
	if cfg.Port < 1 || cfg.Port > 65535 {
		return "", errors.New("set a fixed server.port between 1 and 65535")
	}
	host := strings.TrimSpace(cfg.Host)
	switch host {
	case "", "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	case "localhost":
		host = "127.0.0.1"
	default:
		ip := net.ParseIP(host)
		locals, _ := net.InterfaceAddrs()
		local := ip != nil && ip.IsLoopback()
		for _, addr := range locals {
			if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.Equal(ip) {
				local = true
			}
		}
		if !local {
			return "", errors.New("server.host must be localhost or a numeric address on this Mac")
		}
	}
	scheme := "http"
	if cfg.TLS.Enable {
		scheme = "https"
	}
	return scheme + "://" + net.JoinHostPort(host, strconv.Itoa(cfg.Port)) + "/v1/models", nil
}

func waitForProxy(endpoint, key string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := &http.Client{
		Timeout:       2 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     &http.Transport{},
	}
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	probe := func(key string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return 0
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	for {
		if status := probe(""); (status == http.StatusUnauthorized || status == http.StatusForbidden) && probe(key) == http.StatusOK {
			return nil
		}
		select {
		case <-ctx.Done():
			return errors.New("the LaunchAgent did not accept the configured API key on /v1/models; check the configured port, TLS trust, and server.log")
		case <-ticker.C:
		}
	}
}

func launchPlist(binary, config, dir string) string {
	escape := func(value string) string {
		var b strings.Builder
		_ = xml.EscapeText(&b, []byte(value))
		return b.String()
	}
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--config</string><string>%s</string></array>
<key>WorkingDirectory</key><string>%s</string>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>Umask</key><integer>63</integer>
<key>StandardOutPath</key><string>%s</string>
<key>StandardErrorPath</key><string>%s</string>
</dict></plist>
`, label, escape(binary), escape(config), escape(dir), escape(filepath.Join(dir, "server.log")), escape(filepath.Join(dir, "server.log")))
}

type change struct {
	path, temp, backup string
	applied            bool
}

func stage(path string, mode os.FileMode, data io.Reader) (*change, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".cliproxy-install-*")
	if err != nil {
		return nil, err
	}
	c := &change{path: path, temp: f.Name()}
	errWrite := f.Chmod(mode)
	if errWrite == nil {
		_, errWrite = io.Copy(f, data)
	}
	if errWrite == nil {
		errWrite = f.Sync()
	}
	if err := errors.Join(errWrite, f.Close()); err != nil {
		c.cleanup()
		return nil, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		c.cleanup()
		return nil, errors.New("existing destination must be a regular file")
	}
	if err := os.Link(path, c.temp+".previous"); err != nil {
		c.cleanup()
		return nil, err
	}
	c.backup = c.temp + ".previous"
	return c, nil
}

func (c *change) apply() error {
	if err := os.Rename(c.temp, c.path); err != nil {
		return err
	}
	c.applied = true
	return nil
}

func (c *change) restore() error {
	if !c.applied {
		return nil
	}
	if c.backup == "" {
		return os.Remove(c.path)
	}
	if err := os.Rename(c.backup, c.path); err != nil {
		errBackup := fmt.Errorf("previous file retained at %s: %w", c.backup, err)
		c.backup = ""
		return errBackup
	}
	return nil
}

func (c *change) cleanup() {
	_ = os.Remove(c.temp)
	if c.backup != "" {
		_ = os.Remove(c.backup)
	}
}
