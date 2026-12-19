package registry

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

func writeRawDockerConfig(t *testing.T, configDir, content string) {
	t.Helper()
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf("failed to create Docker config directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(content), 0o600); err != nil {
		t.Fatalf("failed to write Docker config: %v", err)
	}
}

func setupHostDockerConfigTest(t *testing.T, homeDir, dockerConfigDir, useHost string) {
	t.Helper()
	clearRegistryAuthEnvironment(t)
	t.Setenv("DOCKER_AUTH_CONFIG", "")
	previousCurrentUser := currentUser
	t.Cleanup(func() {
		currentUser = previousCurrentUser
	})
	// Clear both HOME (Unix) and USERPROFILE (Windows) so os.UserHomeDir()
	// fails as it does under Bazel's strict action environment.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("DOCKER_CONFIG", dockerConfigDir)
	t.Setenv("REGISTRY_AUTH_FILE", "")
	t.Setenv(EnvUseHostDockerConfig, useHost)
	currentUser = func() (*user.User, error) {
		return &user.User{HomeDir: homeDir}, nil
	}
}

func resolveAuthenticator(t *testing.T, ref string) authn.Authenticator {
	t.Helper()
	parsed, err := name.ParseReference(ref)
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}
	authenticator, err := keychainFromEnvironment().Resolve(parsed.Context().Registry)
	if err != nil {
		t.Fatalf("failed to resolve registry authenticator: %v", err)
	}
	return authenticator
}

func TestHostDockerConfigDisabledByDefault(t *testing.T) {
	for _, value := range []string{"", "0", "false", "FALSE"} {
		t.Run("value="+value, func(t *testing.T) {
			homeDir := t.TempDir()
			writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)
			setupHostDockerConfigTest(t, homeDir, "", value)

			authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
			if authenticator != authn.Anonymous {
				t.Fatal("expected anonymous authenticator when host docker config opt-in is disabled")
			}
			if os.Getenv("REGISTRY_AUTH_FILE") != "" {
				t.Fatal("REGISTRY_AUTH_FILE should remain unset")
			}
		})
	}
}

func TestHostDockerConfigReadsOSHomeWhenEnabled(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)
	setupHostDockerConfigTest(t, homeDir, "", "1")

	authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "user" || authConfig.Password != "pass" {
		t.Fatalf("expected user/pass from host Docker config, got %q/%q", authConfig.Username, authConfig.Password)
	}
	if os.Getenv("HOME") != "" {
		t.Fatal("HOME should remain unset")
	}
	if os.Getenv("USERPROFILE") != "" {
		t.Fatal("USERPROFILE should remain unset")
	}
	if os.Getenv("REGISTRY_AUTH_FILE") != "" {
		t.Fatal("REGISTRY_AUTH_FILE must not be mutated by host Docker config fallback")
	}
}

func TestHostDockerConfigPreservesExplicitDockerConfig(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"auths":{"registry.example.com":{"auth":"c3RhbGU6Y3JlZGVudGlhbHM="},"other.example.com":{"auth":"c3RhbGU6Y3JlZGVudGlhbHM="}}}`)
	explicitConfigDir := t.TempDir()
	writeRawDockerConfig(t, explicitConfigDir, `{"auths":{"registry.example.com":{"auth":"ZXhwbGljaXQ6Y3JlZGVudGlhbHM="}}}`)
	setupHostDockerConfigTest(t, homeDir, explicitConfigDir, "1")

	authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "explicit" || authConfig.Password != "credentials" {
		t.Fatalf("expected explicit Docker config credentials, got %q/%q", authConfig.Username, authConfig.Password)
	}

	// Because DOCKER_CONFIG is explicitly set, the host fallback must not be
	// consulted even for registries absent from the explicit config.
	otherAuth := resolveAuthenticator(t, "other.example.com/project/image:tag")
	if otherAuth != authn.Anonymous {
		t.Fatal("expected host Docker config fallback to be skipped when DOCKER_CONFIG is set")
	}
	if os.Getenv("REGISTRY_AUTH_FILE") != "" {
		t.Fatal("REGISTRY_AUTH_FILE should remain unset")
	}
}

func TestHostDockerConfigIgnoresCredsStoreFailure(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"credsStore":"rules-img-missing-helper"}`)
	setupHostDockerConfigTest(t, homeDir, "", "1")

	authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	if authenticator != authn.Anonymous {
		t.Fatal("expected credsStore failure in host Docker config to fall back to anonymous")
	}
}

func TestHostDockerConfigIgnoresCredHelpersFailure(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"credHelpers":{"registry.example.com":"rules-img-missing-helper"}}`)
	setupHostDockerConfigTest(t, homeDir, "", "1")

	authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	if authenticator != authn.Anonymous {
		t.Fatal("expected credHelpers failure in host Docker config to fall back to anonymous")
	}
}

func TestHostDockerConfigUsesDockerHubKey(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `{"auths":{"https://index.docker.io/v1/":{"auth":"aHViLXVzZXI6aHViLXBhc3M="}}}`)
	setupHostDockerConfigTest(t, homeDir, "", "1")

	authenticator := resolveAuthenticator(t, "ubuntu:latest")
	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "hub-user" || authConfig.Password != "hub-pass" {
		t.Fatalf("expected hub-user/hub-pass from host Docker config, got %q/%q", authConfig.Username, authConfig.Password)
	}
}

func TestHostDockerConfigInvalidJSONReturnsAnonymous(t *testing.T) {
	homeDir := t.TempDir()
	writeRawDockerConfig(t, filepath.Join(homeDir, ".docker"), `not valid json`)
	setupHostDockerConfigTest(t, homeDir, "", "1")

	authenticator := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	if authenticator != authn.Anonymous {
		t.Fatal("expected invalid host Docker config to fall back to anonymous")
	}
}

func TestHostDockerConfigHelperSearch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as a Docker credential helper")
	}
	home := t.TempDir()
	setupHostDockerConfigTest(t, home, "", "1")
	writeRawDockerConfig(t, filepath.Join(home, ".docker"), `{"credsStore":"test-desktop","credHelpers":{"token.example.com":"test-custom"}}`)
	pathDir, fallback := t.TempDir(), filepath.Join(home, ".docker", "bin")
	if err := os.MkdirAll(fallback, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", pathDir)
	writeHelper := func(dir, name, username string) {
		t.Helper()
		script := `#!/bin/sh
[ "$1" = get ] || exit 1
printf '{"Username":"%s","Secret":"secret"}' '` + username + `'
`
		if err := os.WriteFile(filepath.Join(dir, "docker-credential-"+name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeHelper(fallback, "test-desktop", "desktop-user")
	writeHelper(fallback, "test-custom", "<token>")
	k := newHostDockerConfigKeychain(false).(*hostDockerConfigKeychain)
	if runtime.GOOS != "darwin" {
		// Exercise the same lookup on Linux without relying on host installations.
		k.helperDirs = []string{fallback}
	}
	check := func(host, username, password, token string) {
		t.Helper()
		reg, err := name.NewRegistry(host)
		if err != nil {
			t.Fatal(err)
		}
		a, err := k.Resolve(reg)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := a.Authorization()
		if err != nil || cfg.Username != username || cfg.Password != password || cfg.IdentityToken != token {
			t.Fatalf("unexpected helper credentials for %s: %v", host, err)
		}
	}
	check("registry.example.com", "desktop-user", "secret", "")
	check("token.example.com", "", "", "secret")
	t.Setenv("DOCKER_AUTH_CONFIG", `{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)
	check("registry.example.com", "user", "pass", "")
	check("token.example.com", "", "", "secret")
	t.Setenv("DOCKER_AUTH_CONFIG", "")
	writeHelper(pathDir, "test-desktop", "path-user")
	check("registry.example.com", "path-user", "secret", "")
	if os.Getenv("PATH") != pathDir || os.Getenv("HOME") != "" {
		t.Fatal("host helper lookup changed PATH or HOME")
	}
}

func TestHostDockerConfigBazelTestHome(t *testing.T) {
	home, tmp := t.TempDir(), t.TempDir()
	setupHostDockerConfigTest(t, home, "", "1")
	writeRawDockerConfig(t, filepath.Join(home, ".docker"), `{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)
	t.Setenv("TEST_TMPDIR", tmp)
	for _, key := range []string{"HOME", "USERPROFILE"} {
		t.Setenv(key, tmp)
	}
	auth := resolveAuthenticator(t, "registry.example.com/project/image:tag")
	cfg, err := auth.Authorization()
	if err != nil || cfg.Username != "user" {
		t.Fatalf("expected OS home credentials with HOME=TEST_TMPDIR: %v", err)
	}
	writeRawDockerConfig(t, filepath.Join(tmp, ".docker"), "{}")
	if newHostDockerConfigKeychain(false) != nil {
		t.Fatal("test-supplied config must disable the host fallback")
	}
	t.Setenv("TEST_TMPDIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	if newHostDockerConfigKeychain(false) != nil {
		t.Fatal("explicit home must disable the host fallback")
	}
}

func TestHostDockerConfigHelperDeadline(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as a Docker credential helper")
	}
	home, bin := t.TempDir(), t.TempDir()
	setupHostDockerConfigTest(t, home, "", "1")
	writeRawDockerConfig(t, filepath.Join(home, ".docker"), `{"credsStore":"slow"}`)
	if err := os.WriteFile(filepath.Join(bin, "docker-credential-slow"), []byte("#!/bin/sh\nexec /bin/sleep 10\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	k := newHostDockerConfigKeychain(false).(*hostDockerConfigKeychain)
	reg, err := name.NewRegistry("registry.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	auth, err := k.ResolveContext(ctx, reg)
	if auth != authn.Anonymous || err != nil || ctx.Err() != context.DeadlineExceeded || time.Since(start) > 5*time.Second {
		t.Fatalf("expected prompt anonymous fallback at caller deadline, got %v after %v", err, time.Since(start))
	}
}
