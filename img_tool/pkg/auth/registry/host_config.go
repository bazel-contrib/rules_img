package registry

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"sync"

	"github.com/docker/cli/cli/config"
	"github.com/docker/cli/cli/config/configfile"
	"github.com/docker/cli/cli/config/types"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

// EnvUseHostDockerConfig opts in to reading the current OS user's
// ~/.docker/config.json when HOME (or USERPROFILE on Windows), DOCKER_CONFIG,
// and REGISTRY_AUTH_FILE are all unset — for example inside local Bazel build
// actions under --incompatible_strict_action_env.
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
	// mu guards resolution: configfile.GetAuthConfig lazily initializes internal
	// maps, so concurrent resolves must serialize, matching authn.DefaultKeychain.
	mu    sync.Mutex
	cf    *configfile.ConfigFile
	path  string
	debug bool
}

// newHostDockerConfigKeychain returns a keychain backed by
// <os_user_home>/.docker/config.json when no explicit Docker config or home
// directory is present in the environment. Returns nil if the fallback does not
// apply or the config file cannot be read or parsed.
func newHostDockerConfigKeychain(debug bool) authn.Keychain {
	if os.Getenv("REGISTRY_AUTH_FILE") != "" || os.Getenv("DOCKER_CONFIG") != "" {
		return nil
	}
	if _, err := os.UserHomeDir(); err == nil {
		return nil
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

	return &hostDockerConfigKeychain{
		cf:    cf,
		path:  configPath,
		debug: debug,
	}
}

func (k *hostDockerConfigKeychain) Resolve(target authn.Resource) (authn.Authenticator, error) {
	return k.ResolveContext(context.Background(), target)
}

func (k *hostDockerConfigKeychain) ResolveContext(_ context.Context, target authn.Resource) (authn.Authenticator, error) {
	k.mu.Lock()
	defer k.mu.Unlock()

	// Mirror authn.DefaultKeychain: try the full reference and then the bare
	// registry, mapping Docker Hub to its historical config key.
	var cfg, empty types.AuthConfig
	for _, key := range []string{target.String(), target.RegistryStr()} {
		if key == name.DefaultRegistry {
			key = authn.DefaultAuthKey
		}
		var err error
		cfg, err = k.cf.GetAuthConfig(key)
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

var _ authn.Keychain = (*hostDockerConfigKeychain)(nil)
