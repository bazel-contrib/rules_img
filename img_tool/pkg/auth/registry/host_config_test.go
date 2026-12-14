package registry

import (
	"os"
	"os/user"
	"path/filepath"
	"testing"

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
