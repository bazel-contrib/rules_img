package registry

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/types"
	"github.com/docker/docker-credential-helpers/client"
	"github.com/docker/docker-credential-helpers/credentials"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

// EnvUseHostDockerConfig opts in to reading the current OS user's
// ~/.docker/config.json when no explicit config is set and the home directory
// is unset or points to Bazel's TEST_TMPDIR without a Docker config.
//
// Any non-empty value other than "0" or "false" enables it. It is off by
// default because build actions should normally receive credentials explicitly;
// this fallback only works where the action can read the host's home directory
// and does nothing on remote executors.
const EnvUseHostDockerConfig = "IMG_USE_HOST_DOCKER_CONFIG"

var currentUser = user.Current

func useHostDockerConfig() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvUseHostDockerConfig))) {
	case "", "0", "false":
		return false
	default:
		return true
	}
}

// hostDockerConfigKeychain resolves registry credentials from the current OS
// user's ~/.docker/config.json without mutating process environment variables.
// Credential helper failures are treated as "no credentials" (authn.Anonymous)
// so opting in can never break anonymous pulls that would otherwise succeed.
type hostDockerConfigKeychain struct {
	// GetAuthConfig can initialize maps on the shared config. Keep external
	// helper calls outside this lock so a slow helper cannot block other pulls.
	mu         sync.Mutex
	cf         *configfile.ConfigFile
	path       string
	debug      bool
	helperDirs []string
}

// newHostDockerConfigKeychain returns a keychain backed by
// <os_user_home>/.docker/config.json. It returns nil if the fallback does
// not apply or the config file cannot be read or parsed.
func newHostDockerConfigKeychain(debug bool) authn.Keychain {
	if os.Getenv("REGISTRY_AUTH_FILE") != "" || os.Getenv("DOCKER_CONFIG") != "" {
		return nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		// Bazel's test-setup.sh substitutes TEST_TMPDIR for an unset HOME.
		// Respect an explicit home or a config the test installed there.
		tmp := os.Getenv("TEST_TMPDIR")
		if tmp == "" || filepath.Clean(home) != filepath.Clean(tmp) {
			return nil
		}
		if _, err := os.Stat(filepath.Join(home, ".docker", "config.json")); !os.IsNotExist(err) {
			return nil
		}
	}

	u, err := currentUser()
	if err != nil || u == nil || u.HomeDir == "" {
		return nil
	}

	configPath := filepath.Join(u.HomeDir, ".docker", "config.json")
	f, err := os.Open(configPath)
	if err != nil {
		if debug {
			fmt.Fprintf(authDebugLog, "host docker config %s: %v\n", configPath, err)
		}
		return nil
	}
	defer f.Close()

	cf, err := config.LoadFromReader(f)
	if err != nil {
		if debug {
			fmt.Fprintf(authDebugLog, "host docker config %s: parse error: %v\n", configPath, err)
		}
		return nil
	}

	k := &hostDockerConfigKeychain{
		cf:    cf,
		path:  configPath,
		debug: debug,
	}
	if runtime.GOOS == "darwin" {
		k.helperDirs = []string{
			"/Applications/Docker.app/Contents/Resources/bin",
			"/usr/local/bin",
			"/opt/homebrew/bin",
			filepath.Join(u.HomeDir, ".docker", "bin"),
		}
	}
	return k
}

func (k *hostDockerConfigKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	return k.ResolveContext(context.Background(), target)
}

func (k *hostDockerConfigKeychain) ResolveContext(ctx context.Context, target authn.Resource) (authn.Authenticator, error) {
	// Share one deadline across the full reference and registry lookups.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// Mirror authn.DefaultKeychain: try the full reference and then the bare
	// registry, mapping Docker Hub to its historical config key.
	var cfg, empty types.AuthConfig
	for _, key := range []string{target.String(), target.RegistryStr()} {
		if key == name.DefaultRegistry || key == "docker.io" {
			key = authn.DefaultAuthKey
		}
		var err error
		cfg, err = k.getAuthConfig(ctx, key)
		if err != nil {
			// Treat credsStore/credHelpers failures (e.g. helper missing from
			// stripped action PATH or sandboxed keychain error) as "no
			// credentials" so enabling this fallback never breaks anonymous pulls.
			if k.debug {
				fmt.Fprintf(authDebugLog, "host docker config %s for %s: ignoring credential lookup error: %v\n", k.path, target.RegistryStr(), err)
			}
			return authn.Anonymous, nil
		}
		// GetAuthConfig sets ServerAddress; clear it so the "is empty" test below
		// works (see go-containerregistry#1510).
		cfg.ServerAddress = ""
		if cfg != empty {
			break
		}
	}
	if cfg == empty {
		return authn.Anonymous, nil
	}

	return authn.FromConfig(authn.AuthConfig{
		Username:      cfg.Username,
		Password:      cfg.Password,
		Auth:          cfg.Auth,
		IdentityToken: cfg.IdentityToken,
		RegistryToken: cfg.RegistryToken,
	}), nil
}

// getAuthConfig keeps Docker's normal helper selection and PATH precedence.
// Only the opt-in host keychain searches additional macOS install locations.
// Use an absolute executable so concurrent operations never see a changed PATH.
func (k *hostDockerConfigKeychain) getAuthConfig(ctx context.Context, key string) (types.AuthConfig, error) {
	helper, ok := k.cf.CredentialHelpers[key]
	if !ok {
		helper = k.cf.CredentialsStore
	}
	if helper == "" {
		k.mu.Lock()
		defer k.mu.Unlock()
		return k.cf.GetAuthConfig(key)
	}

	// Docker checks DOCKER_AUTH_CONFIG before its native store. Use an empty
	// config to retain Docker's parser and matching rules without starting an
	// unbounded helper process on a miss.
	if os.Getenv(configfile.DockerEnvConfigKey) != "" {
		cfg, err := configfile.New("").GetAuthConfig(key)
		if err != nil || cfg != (types.AuthConfig{}) {
			return cfg, err
		}
	}

	binary := "docker-credential-" + helper
	path, err := exec.LookPath(binary)
	if err != nil && filepath.Base(helper) == helper {
		for _, dir := range k.helperDirs {
			path, err = exec.LookPath(filepath.Join(dir, binary))
			if err == nil {
				break
			}
		}
	}
	if err != nil {
		return types.AuthConfig{}, err
	}
	c, err := client.Get(func(args ...string) client.Program {
		cmd := exec.CommandContext(ctx, path, args...)
		// A descendant may keep the output pipe open after the helper exits.
		cmd.WaitDelay = time.Second
		return helperProgram{cmd}
	}, key)
	if ctx.Err() != nil {
		return types.AuthConfig{}, ctx.Err()
	}
	if credentials.IsErrCredentialsNotFound(err) {
		return types.AuthConfig{}, nil
	}
	if err != nil {
		return types.AuthConfig{}, fmt.Errorf("credential helper %s failed", path)
	}
	// Docker's native credential store uses this sentinel for identity tokens.
	if c.Username == "<token>" {
		return types.AuthConfig{IdentityToken: c.Secret}, nil
	}
	return types.AuthConfig{Username: c.Username, Password: c.Secret}, nil
}

// Adapt a context-bound command to the Docker credential helper client.
type helperProgram struct{ *exec.Cmd }

func (p helperProgram) Input(r io.Reader) { p.Stdin = r }

var _ authn.Keychain = (*hostDockerConfigKeychain)(nil)
