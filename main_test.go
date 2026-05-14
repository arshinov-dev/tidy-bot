package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

func TestParseEnvLine(t *testing.T) {
	tests := []struct {
		name      string
		line      string
		wantKey   string
		wantValue string
		wantOK    bool
	}{
		{
			name:      "plain value",
			line:      `BOT_TOKEN=abc:123`,
			wantKey:   "BOT_TOKEN",
			wantValue: "abc:123",
			wantOK:    true,
		},
		{
			name:      "quoted value",
			line:      `REGISTRATION_PIN="1234"`,
			wantKey:   "REGISTRATION_PIN",
			wantValue: "1234",
			wantOK:    true,
		},
		{
			name:      "export prefix",
			line:      `export REGISTRATION_PIN='5678'`,
			wantKey:   "REGISTRATION_PIN",
			wantValue: "5678",
			wantOK:    true,
		},
		{
			name:      "inline comment",
			line:      `REGISTRATION_PIN=9012 # local pin`,
			wantKey:   "REGISTRATION_PIN",
			wantValue: "9012",
			wantOK:    true,
		},
		{
			name:   "comment",
			line:   `# BOT_TOKEN=abc`,
			wantOK: false,
		},
		{
			name:   "invalid key",
			line:   `BAD KEY=value`,
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			key, value, ok := parseEnvLine(tt.line)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tt.wantOK)
			}
			if key != tt.wantKey {
				t.Fatalf("key = %q, want %q", key, tt.wantKey)
			}
			if value != tt.wantValue {
				t.Fatalf("value = %q, want %q", value, tt.wantValue)
			}
		})
	}
}

func TestLoadEnvFileFromWorkingDirectory(t *testing.T) {
	const tokenKey = "TIDY_BOT_TEST_TOKEN"
	const pinKey = "TIDY_BOT_TEST_PIN"

	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	t.Setenv(tokenKey, "")
	t.Setenv(pinKey, "")
	if err := os.Unsetenv(tokenKey); err != nil {
		t.Fatal(err)
	}
	if err := os.Unsetenv(pinKey); err != nil {
		t.Fatal(err)
	}

	content := tokenKey + `="abc:123"` + "\nexport " + pinKey + `='4321'` + "\n"
	if err := os.WriteFile(filepath.Join(dir, envFileName), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	loadEnvFile()

	if got := os.Getenv(tokenKey); got != "abc:123" {
		t.Fatalf("%s = %q, want %q", tokenKey, got, "abc:123")
	}
	if got := os.Getenv(pinKey); got != "4321" {
		t.Fatalf("%s = %q, want %q", pinKey, got, "4321")
	}
}

func TestLoadEnvFileOverridesExistingEnvironment(t *testing.T) {
	const tokenKey = "TIDY_BOT_TEST_OVERRIDE_TOKEN"

	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	t.Setenv(tokenKey, "from-shell")
	content := tokenKey + `="from-dotenv"` + "\n"
	if err := os.WriteFile(filepath.Join(dir, envFileName), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	loadEnvFile()

	if got := os.Getenv(tokenKey); got != "from-dotenv" {
		t.Fatalf("%s = %q, want %q", tokenKey, got, "from-dotenv")
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	config := loadConfig()
	if !config.Features.PinRegistrationEnabled {
		t.Fatal("default pin registration should be enabled")
	}
	if len(config.Admins) != 0 {
		t.Fatalf("admins = %v, want empty", config.Admins)
	}
}

func TestLoadConfigFromWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	content := `{
  "admins": [101, 202],
  "features": {
    "pin_registration_enabled": false
  }
}
`
	if err := os.WriteFile(filepath.Join(dir, configFileName), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	config := loadConfig()
	if config.Features.PinRegistrationEnabled {
		t.Fatal("pin registration should be disabled from config")
	}
	if len(config.Admins) != 2 || config.Admins[0] != 101 || config.Admins[1] != 202 {
		t.Fatalf("admins = %v, want [101 202]", config.Admins)
	}
}

func TestIsRegisteredAllowsAdmins(t *testing.T) {
	config := Config{
		Admins: []int64{101},
	}

	if !isRegistered(101, config) {
		t.Fatal("admin should be treated as registered")
	}
}

func TestCanRegisterRequiresPinWhenEnabled(t *testing.T) {
	config := Config{
		Features: FeatureConfig{
			PinRegistrationEnabled: true,
		},
	}

	if !canRegister("1234", "1234", config) {
		t.Fatal("matching pin should allow registration")
	}
	if canRegister("", "1234", config) {
		t.Fatal("empty pin should not allow registration when pin registration is enabled")
	}
}

func TestCanRegisterAllowsAnyoneWhenPinDisabled(t *testing.T) {
	config := Config{
		Features: FeatureConfig{
			PinRegistrationEnabled: false,
		},
	}

	if !canRegister("", "1234", config) {
		t.Fatal("registration should be allowed without pin when pin registration is disabled")
	}
}

func TestRememberUserAddsAndUpdatesUser(t *testing.T) {
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	oldStore := store
	store = Store{}
	t.Cleanup(func() {
		store = oldStore
	})

	rememberUser(testMessage(101, "old_name", "Old"))
	if len(store.Users) != 1 {
		t.Fatalf("users length = %d, want 1", len(store.Users))
	}

	rememberUser(testMessage(101, "new_name", "New"))
	if len(store.Users) != 1 {
		t.Fatalf("users length = %d, want 1", len(store.Users))
	}
	if store.Users[0].Username != "new_name" || store.Users[0].Name != "New" {
		t.Fatalf("user = %+v, want updated username and name", store.Users[0])
	}
}

func TestIsRegisteredUserCanBeRememberedOnAnyCommand(t *testing.T) {
	dir := t.TempDir()
	oldWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.Chdir(oldWD); err != nil {
			t.Fatal(err)
		}
	})

	oldStore := store
	store = Store{
		Users: []User{
			{
				ID:       101,
				Username: "before",
				Name:     "Before",
			},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	config := Config{}
	if !isRegistered(101, config) {
		t.Fatal("user should start registered")
	}

	rememberUser(testMessage(101, "after", "After"))

	if len(store.Users) != 1 {
		t.Fatalf("users length = %d, want 1", len(store.Users))
	}
	if store.Users[0].Username != "after" || store.Users[0].Name != "After" {
		t.Fatalf("user = %+v, want updated profile", store.Users[0])
	}
}

func TestFormatAdminUsesKnownUsernameAndID(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{
				ID:       101,
				Username: "admin_user",
				Name:     "Admin",
			},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	if got := formatAdmin(101); got != "@admin_user (101)" {
		t.Fatalf("formatAdmin() = %q, want %q", got, "@admin_user (101)")
	}
	if got := formatAdmin(202); got != "202" {
		t.Fatalf("formatAdmin() = %q, want %q", got, "202")
	}
}

func TestHelpText(t *testing.T) {
	userHelp := helpText(false)
	if !strings.Contains(userHelp, "/start") {
		t.Fatal("user help should contain /start")
	}
	if strings.Contains(userHelp, "/list") {
		t.Fatal("user help should not contain admin-only /list")
	}

	adminHelp := helpText(true)
	if !strings.Contains(adminHelp, "/start") {
		t.Fatal("admin help should contain /start")
	}
	if !strings.Contains(adminHelp, "/list") {
		t.Fatal("admin help should contain /list")
	}
}

func TestShowHelpUsesAdminCommandsForAdmins(t *testing.T) {
	config := Config{
		Admins: []int64{101},
	}

	if !strings.Contains(helpText(isAdmin(101, config)), "/list") {
		t.Fatal("admin should receive admin help")
	}
	if strings.Contains(helpText(isAdmin(202, config)), "/list") {
		t.Fatal("regular user should receive regular help")
	}
}

func testMessage(id int64, username, firstName string) *tgbotapi.Message {
	return &tgbotapi.Message{
		From: &tgbotapi.User{
			ID:        id,
			UserName:  username,
			FirstName: firstName,
		},
	}
}
