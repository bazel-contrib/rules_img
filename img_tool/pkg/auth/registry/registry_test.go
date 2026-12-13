package registry

import (
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
)

func TestMain(m *testing.M) {
	if os.Getenv("RULES_IMG_TEST_CREDENTIAL_HELPER") == "1" && len(os.Args) > 1 && os.Args[1] == "get" {
		fmt.Fprint(os.Stdout, `{"headers":{"Authorization":["Basic dXNlcjpwYXNz"]}}`)
		os.Exit(0)
	}

	os.Exit(m.Run())
}

func clearRegistryAuthEnvironment(t *testing.T) {
	t.Helper()
	for _, name := range []string{
		"IMG_CREDENTIAL_HELPER",
		"IMG_CREDENTIAL_HELPER_OCI_REGISTRY",
		EnvDockerConfigInline,
		EnvRegistryAuthHost,
		EnvRegistryAuthUsername,
		EnvRegistryAuthPassword,
		EnvRegistryAuthBearerToken,
	} {
		t.Setenv(name, "")
	}
}

func TestKeychainFromEnvironmentPrefersConfiguredCredentialHelper(t *testing.T) {
	clearRegistryAuthEnvironment(t)

	helperPath, err := os.Executable()
	if err != nil {
		t.Fatalf("failed to locate test executable: %v", err)
	}

	t.Setenv("RULES_IMG_TEST_CREDENTIAL_HELPER", "1")
	t.Setenv("IMG_CREDENTIAL_HELPER", helperPath)
	t.Setenv(EnvRegistryAuthHost, "registry.example.com")
	t.Setenv(EnvRegistryAuthUsername, "environment-user")
	t.Setenv(EnvRegistryAuthPassword, "environment-pass")
	t.Setenv(EnvDockerConfigInline, `{"auths":{"registry.example.com":{"auth":"aW5saW5lLXVzZXI6aW5saW5lLXBhc3M="}}}`)

	dockerConfigDir := t.TempDir()
	dockerConfig := []byte(`{"credsStore":"rules-img-missing-helper"}`)
	if err := os.WriteFile(filepath.Join(dockerConfigDir, "config.json"), dockerConfig, 0o600); err != nil {
		t.Fatalf("failed to write Docker config: %v", err)
	}
	t.Setenv("DOCKER_CONFIG", dockerConfigDir)

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := keychainFromEnvironment().Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("credential helper should be used before Docker config: %v", err)
	}

	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "user" || authConfig.Password != "pass" {
		t.Fatalf("expected user/pass from credential helper, got %q/%q", authConfig.Username, authConfig.Password)
	}
}

func TestKeychainFromEnvironmentIgnoresEmptyCredentialHelper(t *testing.T) {
	clearRegistryAuthEnvironment(t)

	t.Setenv("IMG_CREDENTIAL_HELPER", "")

	dockerConfigDir := t.TempDir()
	dockerConfig := []byte(`{"auths":{"registry.example.com":{"auth":"dXNlcjpwYXNz"}}}`)
	if err := os.WriteFile(filepath.Join(dockerConfigDir, "config.json"), dockerConfig, 0o600); err != nil {
		t.Fatalf("failed to write Docker config: %v", err)
	}
	t.Setenv("DOCKER_CONFIG", dockerConfigDir)

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := keychainFromEnvironment().Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("empty credential helper should fall through to Docker config: %v", err)
	}

	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "user" || authConfig.Password != "pass" {
		t.Fatalf("expected user/pass from Docker config, got %q/%q", authConfig.Username, authConfig.Password)
	}
}

func TestKeychainFromEnvironmentPrefersOCIRegistryHelper(t *testing.T) {
	clearRegistryAuthEnvironment(t)

	helperPath, err := os.Executable()
	if err != nil {
		t.Fatalf("failed to locate test executable: %v", err)
	}

	t.Setenv("RULES_IMG_TEST_CREDENTIAL_HELPER", "1")
	// The registry-scoped helper is set; the generic one is empty. Registry auth
	// must use the scoped helper regardless.
	t.Setenv("IMG_CREDENTIAL_HELPER", "")
	t.Setenv("IMG_CREDENTIAL_HELPER_OCI_REGISTRY", helperPath)

	dockerConfigDir := t.TempDir()
	dockerConfig := []byte(`{"credsStore":"rules-img-missing-helper"}`)
	if err := os.WriteFile(filepath.Join(dockerConfigDir, "config.json"), dockerConfig, 0o600); err != nil {
		t.Fatalf("failed to write Docker config: %v", err)
	}
	t.Setenv("DOCKER_CONFIG", dockerConfigDir)

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := keychainFromEnvironment().Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("registry-scoped credential helper should be used before Docker config: %v", err)
	}

	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "user" || authConfig.Password != "pass" {
		t.Fatalf("expected user/pass from credential helper, got %q/%q", authConfig.Username, authConfig.Password)
	}
}

func TestKeychainFromEnvironmentPrefersRegistryEnvironment(t *testing.T) {
	clearRegistryAuthEnvironment(t)
	t.Setenv("IMG_CREDENTIAL_HELPER", "")
	t.Setenv(EnvRegistryAuthHost, "registry.example.com")
	t.Setenv(EnvRegistryAuthUsername, "environment-user")
	t.Setenv(EnvRegistryAuthPassword, "environment-pass")
	t.Setenv(EnvDockerConfigInline, `{"auths":{"registry.example.com":{"auth":"aW5saW5lLXVzZXI6aW5saW5lLXBhc3M="}}}`)

	dockerConfigDir := t.TempDir()
	dockerConfig := []byte(`{"auths":{"registry.example.com":{"auth":"ZG9ja2VyOnBhc3M="}}}`)
	if err := os.WriteFile(filepath.Join(dockerConfigDir, "config.json"), dockerConfig, 0o600); err != nil {
		t.Fatalf("failed to write Docker config: %v", err)
	}
	t.Setenv("DOCKER_CONFIG", dockerConfigDir)

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := keychainFromEnvironment().Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("registry environment should be used before injected and on-disk Docker configs: %v", err)
	}

	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.Username != "environment-user" || authConfig.Password != "environment-pass" {
		t.Fatalf("expected user/pass from registry environment, got %q/%q", authConfig.Username, authConfig.Password)
	}
}

func TestEnvironmentKeychainBearerToken(t *testing.T) {
	clearRegistryAuthEnvironment(t)
	t.Setenv(EnvRegistryAuthHost, "registry.example.com")
	t.Setenv(EnvRegistryAuthBearerToken, "registry-token")

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := (environmentKeychain{}).Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("failed to resolve registry environment: %v", err)
	}
	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf("failed to resolve auth config: %v", err)
	}
	if authConfig.RegistryToken != "registry-token" {
		t.Fatalf("expected bearer token from registry environment, got %q", authConfig.RegistryToken)
	}
}

func TestEnvironmentKeychainNormalizesDockerHub(t *testing.T) {
	clearRegistryAuthEnvironment(t)
	t.Setenv(EnvRegistryAuthHost, "docker.io")
	t.Setenv(EnvRegistryAuthUsername, "user")
	t.Setenv(EnvRegistryAuthPassword, "pass")

	ref, err := name.ParseReference("ubuntu:latest")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := (environmentKeychain{}).Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("failed to resolve registry environment: %v", err)
	}
	if authenticator == authn.Anonymous {
		t.Fatal("expected docker.io credentials to match index.docker.io")
	}
}

func TestEnvironmentKeychainIgnoresOtherRegistries(t *testing.T) {
	clearRegistryAuthEnvironment(t)
	t.Setenv(EnvRegistryAuthHost, "registry.example.com")
	t.Setenv(EnvRegistryAuthUsername, "incomplete-credentials")

	ref, err := name.ParseReference("other.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	authenticator, err := (environmentKeychain{}).Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf("failed to resolve registry environment: %v", err)
	}
	if authenticator != authn.Anonymous {
		t.Fatal("expected credentials to be ignored for another registry")
	}
}

func TestEnvironmentKeychainRejectsInvalidConfiguration(t *testing.T) {
	tests := []struct {
		name        string
		host        string
		username    string
		password    string
		bearerToken string
	}{
		{
			name:     "missing host",
			username: "user",
			password: "pass",
		},
		{
			name:     "missing password",
			host:     "registry.example.com",
			username: "user",
		},
		{
			name:        "mixed authentication",
			host:        "registry.example.com",
			username:    "user",
			password:    "pass",
			bearerToken: "registry-token",
		},
		{
			name:     "invalid host",
			host:     "https://registry.example.com",
			username: "user",
			password: "pass",
		},
	}

	ref, err := name.ParseReference("registry.example.com/project/image:tag")
	if err != nil {
		t.Fatalf("failed to parse registry reference: %v", err)
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			clearRegistryAuthEnvironment(t)
			t.Setenv(EnvRegistryAuthHost, test.host)
			t.Setenv(EnvRegistryAuthUsername, test.username)
			t.Setenv(EnvRegistryAuthPassword, test.password)
			t.Setenv(EnvRegistryAuthBearerToken, test.bearerToken)

			if _, err := (environmentKeychain{}).Resolve(ref.Context().Registry); err == nil {
				t.Fatal("expected invalid registry environment to fail")
			}
		})
	}
}

func TestOCIRegistryCredentialHelperPrecedence(t *testing.T) {
	t.Setenv("IMG_CREDENTIAL_HELPER", "generic")
	t.Setenv("IMG_CREDENTIAL_HELPER_REMOTE_CACHE", "cache")
	t.Setenv("IMG_CREDENTIAL_HELPER_OCI_REGISTRY", "registry")
	if got := OCIRegistryCredentialHelper(); got != "registry" {
		t.Fatalf("expected registry-scoped helper to take precedence, got %q", got)
	}
}

func TestOCIRegistryCredentialHelperFallsBackToGeneric(t *testing.T) {
	t.Setenv("IMG_CREDENTIAL_HELPER", "generic")
	t.Setenv("IMG_CREDENTIAL_HELPER_OCI_REGISTRY", "")
	if got := OCIRegistryCredentialHelper(); got != "generic" {
		t.Fatalf("expected fallback to generic helper, got %q", got)
	}
}

func TestRemoteCacheCredentialHelperPrecedence(t *testing.T) {
	t.Setenv("IMG_CREDENTIAL_HELPER", "generic")
	t.Setenv("IMG_CREDENTIAL_HELPER_OCI_REGISTRY", "registry")
	t.Setenv("IMG_CREDENTIAL_HELPER_REMOTE_CACHE", "cache")
	if got := RemoteCacheCredentialHelper(); got != "cache" {
		t.Fatalf("expected remote-cache-scoped helper to take precedence, got %q", got)
	}
}

func TestRemoteCacheCredentialHelperFallsBackToGeneric(t *testing.T) {
	t.Setenv("IMG_CREDENTIAL_HELPER", "generic")
	t.Setenv("IMG_CREDENTIAL_HELPER_REMOTE_CACHE", "")
	if got := RemoteCacheCredentialHelper(); got != "generic" {
		t.Fatalf("expected fallback to generic helper, got %q", got)
	}
}

const dockerConfigEnv = "DOCKER_CONFIG"
const dockerConfigDirName = ".docker"
const dockerConfigFileName = "config.json"
const dockerConfigTemplate = `{"auths":{%q:{"auth":%q}}}`
const homeEnv = "HOME"
const registryAuthFileEnv = "REGISTRY_AUTH_FILE"
const testRegistryHost = "registry.example.com"
const testRegistryReference = testRegistryHost + "/project/image:tag"
const discoveredAuth = "dXNlcjpwYXNz"
const discoveredUsername = "user"
const discoveredPassword = "pass"
const staleAuth = "c3RhbGU6Y3JlZGVudGlhbHM="
const explicitAuth = "ZXhwbGljaXQ6Y3JlZGVudGlhbHM="
const explicitUsername = "explicit"
const explicitPassword = "credentials"
const createDockerConfigDirError = "failed to create Docker config directory: %v"
const writeDockerConfigError = "failed to write Docker config: %v"
const parseRegistryReferenceError = "failed to parse registry reference: %v"
const resolveRegistryAuthenticatorError = "failed to resolve registry authenticator: %v"
const resolveAuthConfigError = "failed to resolve auth config: %v"
const unexpectedDiscoveredCredentialsError = "expected user/pass from Docker config, got %q/%q"
const homeRestoredError = "HOME should remain unset"
const unexpectedRegistryAuthFileError = "expected registry auth file to point at Docker config, got %q"
const unexpectedExplicitCredentialsError = "expected explicit Docker config credentials, got %q/%q"
const overriddenRegistryAuthFileError = "REGISTRY_AUTH_FILE should remain unset when DOCKER_CONFIG is explicit"

func writeDockerConfig(t *testing.T, configDir, auth string) {
	t.Helper()
	if err := os.MkdirAll(configDir, 0o700); err != nil {
		t.Fatalf(createDockerConfigDirError, err)
	}
	dockerConfig := []byte(fmt.Sprintf(dockerConfigTemplate, testRegistryHost, auth))
	if err := os.WriteFile(filepath.Join(configDir, dockerConfigFileName), dockerConfig, 0o600); err != nil {
		t.Fatalf(writeDockerConfigError, err)
	}
}

func setRegistryAuthEnvironment(t *testing.T, homeDir, dockerConfigDir string) {
	t.Helper()
	previousCurrentUser := currentUser
	t.Cleanup(func() {
		currentUser = previousCurrentUser
	})
	t.Setenv(homeEnv, "")
	t.Setenv(dockerConfigEnv, dockerConfigDir)
	t.Setenv(registryAuthFileEnv, "")
	currentUser = func() (*user.User, error) {
		return &user.User{HomeDir: homeDir}, nil
	}
}

func resolveRegistryCredentials(t *testing.T) (string, string) {
	t.Helper()
	ref, err := name.ParseReference(testRegistryReference)
	if err != nil {
		t.Fatalf(parseRegistryReferenceError, err)
	}
	authenticator, err := keychainFromEnvironment().Resolve(ref.Context().Registry)
	if err != nil {
		t.Fatalf(resolveRegistryAuthenticatorError, err)
	}
	authConfig, err := authenticator.Authorization()
	if err != nil {
		t.Fatalf(resolveAuthConfigError, err)
	}
	return authConfig.Username, authConfig.Password
}

func TestKeychainFromEnvironmentUsesOSHomeDockerConfig(t *testing.T) {
	homeDir := t.TempDir()
	dockerConfigDir := filepath.Join(homeDir, dockerConfigDirName)
	writeDockerConfig(t, dockerConfigDir, discoveredAuth)
	setRegistryAuthEnvironment(t, homeDir, "")

	username, password := resolveRegistryCredentials(t)
	if username != discoveredUsername || password != discoveredPassword {
		t.Fatalf(unexpectedDiscoveredCredentialsError, username, password)
	}
	if os.Getenv(homeEnv) != "" {
		t.Fatal(homeRestoredError)
	}
	if got := os.Getenv(registryAuthFileEnv); got != filepath.Join(dockerConfigDir, dockerConfigFileName) {
		t.Fatalf(unexpectedRegistryAuthFileError, got)
	}
}

func TestKeychainFromEnvironmentPreservesExplicitDockerConfig(t *testing.T) {
	homeDir := t.TempDir()
	writeDockerConfig(t, filepath.Join(homeDir, dockerConfigDirName), staleAuth)
	explicitConfigDir := t.TempDir()
	writeDockerConfig(t, explicitConfigDir, explicitAuth)
	setRegistryAuthEnvironment(t, homeDir, explicitConfigDir)

	username, password := resolveRegistryCredentials(t)
	if username != explicitUsername || password != explicitPassword {
		t.Fatalf(unexpectedExplicitCredentialsError, username, password)
	}
	if os.Getenv(homeEnv) != "" {
		t.Fatal(homeRestoredError)
	}
	if os.Getenv(registryAuthFileEnv) != "" {
		t.Fatal(overriddenRegistryAuthFileError)
	}
}
