package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	if !config.Features.CleaningRemindersEnabled {
		t.Fatal("default cleaning reminders should be enabled")
	}
	if config.Cleaning.Timezone != "Europe/Moscow" {
		t.Fatalf("cleaning timezone = %q, want %q", config.Cleaning.Timezone, "Europe/Moscow")
	}
	if config.Cleaning.PackageAPDFPath != "reglamentA.pdf" || config.Cleaning.PackageBPDFPath != "reglamentB.pdf" {
		t.Fatalf("package pdf paths = %q and %q, want defaults", config.Cleaning.PackageAPDFPath, config.Cleaning.PackageBPDFPath)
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
	if config.Cleaning.Timezone != "Europe/Moscow" {
		t.Fatalf("cleaning timezone = %q, want default %q", config.Cleaning.Timezone, "Europe/Moscow")
	}
	if config.Cleaning.PackageAPDFPath != "reglamentA.pdf" || config.Cleaning.PackageBPDFPath != "reglamentB.pdf" {
		t.Fatalf("package pdf paths = %q and %q, want defaults", config.Cleaning.PackageAPDFPath, config.Cleaning.PackageBPDFPath)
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

func TestMainMenuKeyboardForUserAndAdmin(t *testing.T) {
	userKeyboard := mainMenuKeyboard(false)
	if !keyboardHasButton(userKeyboard, menuButtonCalendar) {
		t.Fatalf("user keyboard should contain %q", menuButtonCalendar)
	}
	if !keyboardHasButton(userKeyboard, menuButtonPhotoReport) {
		t.Fatalf("user keyboard should contain %q", menuButtonPhotoReport)
	}
	if keyboardHasButton(userKeyboard, menuButtonLogs) {
		t.Fatalf("user keyboard should not contain %q", menuButtonLogs)
	}

	adminKeyboard := mainMenuKeyboard(true)
	if !keyboardHasButton(adminKeyboard, menuButtonUsers) || !keyboardHasButton(adminKeyboard, menuButtonLogs) || !keyboardHasButton(adminKeyboard, menuButtonCleaningDebug) || !keyboardHasButton(adminKeyboard, menuButtonAdmin) {
		t.Fatal("admin keyboard should contain admin buttons")
	}
}

func TestMenuMessageAddsKeyboardForRegisteredUser(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{{ID: 101, Username: "alice"}},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	message := menuMessage(101, 101, "hello", Config{})
	keyboard, ok := message.ReplyMarkup.(tgbotapi.ReplyKeyboardMarkup)
	if !ok {
		t.Fatalf("reply markup type = %T, want ReplyKeyboardMarkup", message.ReplyMarkup)
	}
	if !keyboardHasButton(keyboard, menuButtonCalendar) {
		t.Fatalf("keyboard should contain %q", menuButtonCalendar)
	}
}

func TestResetUsersExceptKeepsRequester(t *testing.T) {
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
			{ID: 101, Username: "alice"},
			{ID: 202, Username: "bob"},
			{ID: 303, Username: "charlie"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	removed := resetUsersExcept(User{ID: 101, Username: "new_alice"})
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if len(store.Users) != 1 || store.Users[0].ID != 101 || store.Users[0].Username != "new_alice" {
		t.Fatalf("users = %+v, want only requester", store.Users)
	}
}

func TestResetAllUsersClearsStore(t *testing.T) {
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
		Users: []User{{ID: 101}, {ID: 202}},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	removed := resetAllUsers()
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if len(store.Users) != 0 {
		t.Fatalf("users = %+v, want empty", store.Users)
	}
}

func TestRemoveUserFromDataDeletesUserAndReplacesSchedule(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-25", Users: []int64{303, 101}},
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}
	users := []User{
		{ID: 101, Username: "leaver"},
		{ID: 202, Username: "bob"},
		{ID: 303, Username: "charlie"},
		{ID: 404, Username: "diana"},
	}
	pickFirst := func(candidates []int64) (int64, error) {
		return candidates[0], nil
	}

	nextConfig, nextUsers, result, err := removeUserFromData(config, users, 101, pickFirst, loc)
	if err != nil {
		t.Fatal(err)
	}

	if !result.UserRemoved || result.RemovedUser.Username != "leaver" {
		t.Fatalf("result = %+v, want removed leaver", result)
	}
	if len(nextUsers) != 3 || containsUserID(userIDsFromUsers(nextUsers), 101) {
		t.Fatalf("nextUsers = %+v, want without 101", nextUsers)
	}
	if len(result.Changes) != 2 {
		t.Fatalf("changes length = %d, want 2", len(result.Changes))
	}
	if nextConfig.Cleaning.Schedule[0].WeekStart != "2026-05-18" {
		t.Fatalf("first week = %+v, want sorted 2026-05-18", nextConfig.Cleaning.Schedule[0])
	}
	for _, week := range nextConfig.Cleaning.Schedule {
		if containsUserID(week.Users, 101) {
			t.Fatalf("week still contains removed user: %+v", week)
		}
		if week.Users[0] == week.Users[1] {
			t.Fatalf("week has duplicate users: %+v", week)
		}
	}
	if config.Cleaning.Schedule[0].Users[1] != 101 {
		t.Fatal("original config should not be mutated")
	}
}

func TestRemoveUserFromDataRejectsWhenNoReplacementAvailable(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{{WeekStart: "2026-05-18", Users: []int64{101, 202}}},
		},
	}
	users := []User{{ID: 101}, {ID: 202}}

	_, _, _, err := removeUserFromData(config, users, 101, nil, loc)
	if err == nil {
		t.Fatal("expected no replacement error")
	}
	if !strings.Contains(err.Error(), "Не хватает зарегистрированных пользователей") {
		t.Fatalf("err = %v, want no replacement error", err)
	}
}

func TestRemoveUserFromDataDeletesUserWithoutScheduleChanges(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{{WeekStart: "2026-05-18", Users: []int64{202, 303}}},
		},
	}
	users := []User{{ID: 101}, {ID: 202}, {ID: 303}}

	nextConfig, nextUsers, result, err := removeUserFromData(config, users, 101, nil, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Changes) != 0 {
		t.Fatalf("changes = %+v, want none", result.Changes)
	}
	if len(nextUsers) != 2 || containsUserID(userIDsFromUsers(nextUsers), 101) {
		t.Fatalf("nextUsers = %+v, want without 101", nextUsers)
	}
	if nextConfig.Cleaning.Schedule[0].Users[0] != 202 || nextConfig.Cleaning.Schedule[0].Users[1] != 303 {
		t.Fatalf("schedule = %+v, want unchanged", nextConfig.Cleaning.Schedule)
	}
}

func TestGenerateCleaningScheduleAppendsBalancedWeeks(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{{WeekStart: "2026-08-31", Users: []int64{101, 202}}},
		},
	}
	users := []User{{ID: 101}, {ID: 202}, {ID: 303}, {ID: 404}}
	startDate := time.Date(2026, 9, 7, 0, 0, 0, 0, loc)

	nextConfig, result, err := generateCleaningSchedule(config, users, startDate, 4, false, loc, noShuffleUserIDs)
	if err != nil {
		t.Fatal(err)
	}

	if result.Replace {
		t.Fatal("replace should be false")
	}
	if len(result.Generated) != 4 {
		t.Fatalf("generated = %d, want 4", len(result.Generated))
	}
	if len(nextConfig.Cleaning.Schedule) != 5 {
		t.Fatalf("schedule length = %d, want 5", len(nextConfig.Cleaning.Schedule))
	}
	if nextConfig.Cleaning.Schedule[1].WeekStart != "2026-09-07" {
		t.Fatalf("first generated week = %+v, want 2026-09-07", nextConfig.Cleaning.Schedule[1])
	}

	seenPairs := make(map[string]bool)
	for _, week := range result.Generated {
		if len(week.Users) != 2 {
			t.Fatalf("week = %+v, want two users", week)
		}
		if week.Users[0] == week.Users[1] {
			t.Fatalf("week has duplicate users: %+v", week)
		}
		key := cleaningPairKey(week.Users[0], week.Users[1])
		if seenPairs[key] {
			t.Fatalf("pair %s repeated in generated weeks", key)
		}
		seenPairs[key] = true
	}
}

func TestGenerateCleaningScheduleRejectsExistingWeekWithoutReplace(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{{WeekStart: "2026-09-07", Users: []int64{101, 202}}},
		},
	}
	users := []User{{ID: 101}, {ID: 202}, {ID: 303}}
	startDate := time.Date(2026, 9, 7, 0, 0, 0, 0, loc)

	_, _, err := generateCleaningSchedule(config, users, startDate, 2, false, loc, noShuffleUserIDs)
	if err == nil {
		t.Fatal("expected existing week conflict")
	}
	if !strings.Contains(err.Error(), "уже есть в расписании") {
		t.Fatalf("err = %v, want conflict", err)
	}
}

func TestGenerateCleaningScheduleReplaceRemovesFutureWeeks(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-08-31", Users: []int64{101, 202}},
				{WeekStart: "2026-09-07", Users: []int64{303, 404}},
				{WeekStart: "2026-11-02", Users: []int64{101, 303}},
			},
		},
	}
	users := []User{{ID: 101}, {ID: 202}, {ID: 303}, {ID: 404}}
	startDate := time.Date(2026, 9, 7, 0, 0, 0, 0, loc)

	nextConfig, result, err := generateCleaningSchedule(config, users, startDate, 2, true, loc, noShuffleUserIDs)
	if err != nil {
		t.Fatal(err)
	}

	if !result.Replace {
		t.Fatal("replace should be true")
	}
	if len(result.Removed) != 2 {
		t.Fatalf("removed = %d, want 2", len(result.Removed))
	}
	if len(result.Generated) != 2 {
		t.Fatalf("generated = %d, want 2", len(result.Generated))
	}
	if len(nextConfig.Cleaning.Schedule) != 3 {
		t.Fatalf("schedule length = %d, want 3", len(nextConfig.Cleaning.Schedule))
	}
	if nextConfig.Cleaning.Schedule[0].WeekStart != "2026-08-31" {
		t.Fatalf("past week changed: %+v", nextConfig.Cleaning.Schedule[0])
	}
	if nextConfig.Cleaning.Schedule[1].WeekStart != "2026-09-07" || nextConfig.Cleaning.Schedule[2].WeekStart != "2026-09-14" {
		t.Fatalf("generated weeks = %+v, want 2026-09-07 and 2026-09-14", nextConfig.Cleaning.Schedule[1:])
	}
}

func TestParseGenerateScheduleArgs(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")

	startDate, weekCount, replace, err := parseGenerateScheduleArgs([]string{"generate_schedule", "2026-09-07", "12", "replace", "confirm"}, loc)
	if err != nil {
		t.Fatal(err)
	}
	if startDate.Format("2006-01-02") != "2026-09-07" || weekCount != 12 || !replace {
		t.Fatalf("parsed = %s %d %v, want 2026-09-07 12 true", startDate.Format("2006-01-02"), weekCount, replace)
	}

	if _, _, _, err := parseGenerateScheduleArgs([]string{"generate_schedule", "2026-09-08", "12"}, loc); err == nil {
		t.Fatal("expected non-monday error")
	}
	if _, _, _, err := parseGenerateScheduleArgs([]string{"generate_schedule", "2026-09-07", "12", "oops"}, loc); err == nil {
		t.Fatal("expected unknown argument error")
	}
}

func noShuffleUserIDs(_ []int64) error {
	return nil
}

func userIDsFromUsers(users []User) []int64 {
	userIDs := make([]int64, 0, len(users))
	for _, user := range users {
		userIDs = append(userIDs, user.ID)
	}
	return userIDs
}

func TestResetCleaningScheduleClearsSchedule(t *testing.T) {
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{303, 404}},
			},
		},
	}

	nextConfig, removed := resetCleaningSchedule(config)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2", removed)
	}
	if len(nextConfig.Cleaning.Schedule) != 0 {
		t.Fatalf("schedule = %+v, want empty", nextConfig.Cleaning.Schedule)
	}
	if len(config.Cleaning.Schedule) != 2 {
		t.Fatal("original config should not be mutated")
	}
}

func TestCleaningScheduleXLSXRoundTrip(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	schedule := []CleaningWeek{
		{WeekStart: "2026-05-25", Users: []int64{303, 404}},
		{WeekStart: "2026-05-18", Users: []int64{101, 202}},
	}

	data, err := cleaningScheduleXLSX(schedule)
	if err != nil {
		t.Fatal(err)
	}

	weeks, err := cleaningScheduleFromXLSX(data, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(weeks) != 2 {
		t.Fatalf("weeks length = %d, want 2", len(weeks))
	}
	if weeks[0].WeekStart != "2026-05-18" || weeks[0].Users[0] != 101 || weeks[0].Users[1] != 202 {
		t.Fatalf("first week = %+v, want sorted 2026-05-18", weeks[0])
	}
}

func TestCleaningScheduleTemplateBytesCanBeImported(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	data, err := buildCleaningScheduleXLSX([]CleaningScheduleExcelRow{
		{WeekStart: "2026-05-18", UserIDA: 123456789, UserIDB: 987654321},
	})
	if err != nil {
		t.Fatal(err)
	}

	weeks, err := cleaningScheduleFromXLSX(data, loc)
	if err != nil {
		t.Fatal(err)
	}
	if len(weeks) == 0 {
		t.Fatal("template should contain one example week")
	}
}

func TestCleaningScheduleFromMatrixValidatesRows(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")

	matrix := [][]string{
		{"week_start", "user_id_a", "user_id_b"},
		{"2026-05-19", "101", "202"},
	}
	if _, err := cleaningScheduleFromMatrix(matrix, loc); err == nil {
		t.Fatal("expected non-monday error")
	}

	matrix = [][]string{
		{"week_start", "user_id_a", "user_id_b"},
		{"2026-05-18", "101", "101"},
	}
	if _, err := cleaningScheduleFromMatrix(matrix, loc); err == nil {
		t.Fatal("expected duplicate user error")
	}

	matrix = [][]string{
		{"week_start", "user_id_a", "user_id_b"},
		{"2026-05-18", "101", "202"},
		{"2026-05-18", "303", "404"},
	}
	if _, err := cleaningScheduleFromMatrix(matrix, loc); err == nil {
		t.Fatal("expected duplicate week error")
	}
}

func TestParseCleaningScheduleWeekStartSupportsExcelSerial(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")

	date, err := parseCleaningScheduleWeekStart("46160", loc)
	if err != nil {
		t.Fatal(err)
	}
	if date.Format("2006-01-02") != "2026-05-18" {
		t.Fatalf("date = %s, want 2026-05-18", date.Format("2006-01-02"))
	}
}

func TestParseCleaningScheduleUserIDSupportsExcelFormats(t *testing.T) {
	id, err := parseCleaningScheduleUserID("1.125660868E+09")
	if err != nil {
		t.Fatal(err)
	}
	if id != 1125660868 {
		t.Fatalf("id = %d, want 1125660868", id)
	}

	if _, err := parseCleaningScheduleUserID("123.5"); err == nil {
		t.Fatal("expected fractional id error")
	}
}

func TestAdminArgsFromCaption(t *testing.T) {
	args, ok := adminArgsFromCaption("/admin import_schedule confirm")
	if !ok {
		t.Fatal("expected admin caption")
	}
	if len(args) != 2 || args[0] != "import_schedule" || args[1] != "confirm" {
		t.Fatalf("args = %v, want import_schedule confirm", args)
	}
}

func TestScheduleImportDocumentUsesReplyDocument(t *testing.T) {
	document := &tgbotapi.Document{FileID: "file-id", FileName: "schedule.xlsx"}
	msg := &tgbotapi.Message{
		ReplyToMessage: &tgbotapi.Message{
			Document: document,
		},
	}

	got, ok := scheduleImportDocument(msg)
	if !ok {
		t.Fatal("expected reply document")
	}
	if got != document {
		t.Fatalf("document = %+v, want reply document", got)
	}
}

func TestAdminLogsText(t *testing.T) {
	oldState := appState
	appState = AppState{
		AdminLogs: []AdminLogEntry{
			{Time: "2026-05-15 10:00:00", Level: "INFO", Message: "Первое событие"},
			{Time: "2026-05-15 10:01:00", Level: "WARN", Message: "Второе событие"},
		},
	}
	t.Cleanup(func() {
		appState = oldState
	})

	text := adminLogsText(1)
	if strings.Contains(text, "Первое событие") {
		t.Fatalf("text = %q, should only show latest event", text)
	}
	if !strings.Contains(text, "Второе событие") {
		t.Fatalf("text = %q, want latest event", text)
	}
}

func TestAddAdminLogKeepsLimit(t *testing.T) {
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

	oldState := appState
	appState = AppState{}
	t.Cleanup(func() {
		appState = oldState
	})

	for i := 0; i < maxAdminLogEntries+5; i++ {
		addAdminLog("info", "event %d", i)
	}

	if len(appState.AdminLogs) != maxAdminLogEntries {
		t.Fatalf("admin logs length = %d, want %d", len(appState.AdminLogs), maxAdminLogEntries)
	}
	if appState.AdminLogs[0].Message != "event 5" {
		t.Fatalf("first log = %q, want %q", appState.AdminLogs[0].Message, "event 5")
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

func TestDueCleaningReminderJobs(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{
					WeekStart: "2026-05-18",
					Users:     []int64{101, 202},
				},
			},
		},
	}

	tests := []struct {
		name    string
		now     time.Time
		wantKey string
	}{
		{
			name:    "week before",
			now:     time.Date(2026, 5, 11, 13, 10, 30, 0, loc),
			wantKey: "week_before",
		},
		{
			name:    "three days before",
			now:     time.Date(2026, 5, 15, 13, 10, 0, 0, loc),
			wantKey: "three_days_before",
		},
		{
			name:    "day before",
			now:     time.Date(2026, 5, 17, 13, 10, 0, 0, loc),
			wantKey: "day_before",
		},
		{
			name:    "week start",
			now:     time.Date(2026, 5, 18, 8, 0, 0, 0, loc),
			wantKey: "week_start",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			jobs := dueCleaningReminderJobs(config, tt.now, loc)
			if len(jobs) != 2 {
				t.Fatalf("jobs length = %d, want 2", len(jobs))
			}
			if jobs[0].Reminder.Key != tt.wantKey || jobs[1].Reminder.Key != tt.wantKey {
				t.Fatalf("job keys = %q and %q, want %q", jobs[0].Reminder.Key, jobs[1].Reminder.Key, tt.wantKey)
			}
			if jobs[0].UserID != 101 || jobs[0].PartnerID != 202 {
				t.Fatalf("first job = %+v, want user 101 and partner 202", jobs[0])
			}
			if jobs[1].UserID != 202 || jobs[1].PartnerID != 101 {
				t.Fatalf("second job = %+v, want user 202 and partner 101", jobs[1])
			}
		})
	}
}

func TestDueCleaningReminderJobsSkipsOtherMinute(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{
					WeekStart: "2026-05-18",
					Users:     []int64{101, 202},
				},
			},
		},
	}

	now := time.Date(2026, 5, 11, 13, 11, 0, 0, loc)
	if jobs := dueCleaningReminderJobs(config, now, loc); len(jobs) != 0 {
		t.Fatalf("jobs length = %d, want 0", len(jobs))
	}
}

func TestCleaningPackageAssignmentGivesDifferentPackages(t *testing.T) {
	week := CleaningWeek{WeekStart: "2026-05-18", Users: []int64{101, 202}}

	assignment := newCleaningPackageAssignment(week, false)
	firstPackage, ok := cleaningPackageForUser(assignment, 101)
	if !ok {
		t.Fatal("first user package missing")
	}
	secondPackage, ok := cleaningPackageForUser(assignment, 202)
	if !ok {
		t.Fatal("second user package missing")
	}
	if firstPackage != "A" || secondPackage != "B" {
		t.Fatalf("packages = %q and %q, want A and B", firstPackage, secondPackage)
	}

	flipped := newCleaningPackageAssignment(week, true)
	firstPackage, _ = cleaningPackageForUser(flipped, 101)
	secondPackage, _ = cleaningPackageForUser(flipped, 202)
	if firstPackage != "B" || secondPackage != "A" {
		t.Fatalf("flipped packages = %q and %q, want B and A", firstPackage, secondPackage)
	}
}

func TestCleaningPackagePDFPathForWeekStart(t *testing.T) {
	config := Config{
		Cleaning: CleaningConfig{
			PackageAPDFPath: "reglamentA.pdf",
			PackageBPDFPath: "reglamentB.pdf",
		},
	}

	path, caption, ok := cleaningPackagePDFPath(CleaningReminderJob{
		Reminder: CleaningReminder{Key: "week_start"},
		Package:  "A",
	}, config)
	if !ok {
		t.Fatal("package A pdf should be configured")
	}
	if path != "reglamentA.pdf" || caption != "Пакет уборки A" {
		t.Fatalf("path/caption = %q/%q, want package A pdf", path, caption)
	}

	if _, _, ok := cleaningPackagePDFPath(CleaningReminderJob{
		Reminder: CleaningReminder{Key: "day_before"},
		Package:  "A",
	}, config); ok {
		t.Fatal("package pdf should only be sent on week_start")
	}
}

func TestCleaningReminderTextIncludesPackageAndPhotoInstruction(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	job := CleaningReminderJob{
		Reminder:      CleaningReminder{Key: "week_start"},
		Week:          CleaningWeek{WeekStart: "2026-05-18", Users: []int64{101, 202}},
		WeekStartDate: time.Date(2026, 5, 18, 0, 0, 0, 0, loc),
		UserID:        101,
		PartnerID:     202,
		Package:       "A",
	}

	text := cleaningReminderText(job)
	if !strings.Contains(text, "Ваш пакет уборки: Пакет A.") {
		t.Fatalf("text = %q, want package line", text)
	}
	if !strings.Contains(text, "фото заполненного листка") {
		t.Fatalf("text = %q, want photo instruction", text)
	}
}

func TestActiveCleaningAssignmentForUser(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	assignment, ok := activeCleaningAssignmentForUser(config, 101, time.Date(2026, 5, 20, 12, 0, 0, 0, loc), loc)
	if !ok {
		t.Fatal("expected active assignment")
	}
	if assignment.Week.WeekStart != "2026-05-18" {
		t.Fatalf("week start = %q, want 2026-05-18", assignment.Week.WeekStart)
	}

	if _, ok := activeCleaningAssignmentForUser(config, 101, time.Date(2026, 5, 24, 12, 0, 0, 0, loc), loc); ok {
		t.Fatal("assignment should not be active after Saturday")
	}
}

func TestCleaningReminderTextIncludesPartner(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{
				ID:       202,
				Username: "partner",
				Name:     "Partner",
			},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	job := CleaningReminderJob{
		Reminder:      CleaningReminder{Key: "week_start"},
		Week:          CleaningWeek{WeekStart: "2026-05-18", Users: []int64{101, 202}},
		WeekStartDate: time.Date(2026, 5, 18, 0, 0, 0, 0, loc),
		UserID:        101,
		PartnerID:     202,
	}

	text := cleaningReminderText(job)
	if !strings.Contains(text, "@partner") {
		t.Fatalf("text = %q, want partner username", text)
	}
	if strings.Contains(text, "@partner (202)") {
		t.Fatalf("text = %q, should not show partner id in user-facing reminder", text)
	}
	if !strings.Contains(text, "18.05-23.05") {
		t.Fatalf("text = %q, want cleaning week range", text)
	}
}

func TestCalendarTextForUserShowsPersonalScheduleOnly(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
			{ID: 303, Username: "charlie", Name: "Charlie"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{202, 303}},
			},
		},
	}

	text := calendarText(101, false, config, time.Date(2026, 5, 15, 12, 0, 0, 0, loc), loc)
	if strings.Contains(text, "Ближайшая неделя уборки") {
		t.Fatalf("text = %q, user calendar should not contain global nearest week section", text)
	}
	if strings.Contains(text, "@alice (101) + @bob (202)") {
		t.Fatalf("text = %q, user calendar should not contain pair summary for own nearest week", text)
	}
	if !strings.Contains(text, "Ваша неделя уборки") {
		t.Fatalf("text = %q, want personal week section", text)
	}
	if !strings.Contains(text, "18.05-23.05 — напарник: @bob") {
		t.Fatalf("text = %q, want personal assignment", text)
	}
	if !strings.Contains(text, "других назначений пока нет") {
		t.Fatalf("text = %q, want no other personal assignments message", text)
	}
}

func TestCalendarTextShowsNextPersonalScheduleWithoutDuplicatingNearest(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
			{ID: 303, Username: "charlie", Name: "Charlie"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{202, 303}},
			},
		},
	}

	text := calendarText(202, false, config, time.Date(2026, 5, 15, 12, 0, 0, 0, loc), loc)
	if strings.Count(text, "18.05-23.05 — напарник: @alice") != 1 {
		t.Fatalf("text = %q, should contain nearest personal assignment once", text)
	}
	if !strings.Contains(text, "25.05-30.05 — напарник: @charlie") {
		t.Fatalf("text = %q, want next personal assignment", text)
	}
}

func TestCalendarTextForAdminShowsGlobalNearestWeek(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
			{ID: 303, Username: "charlie", Name: "Charlie"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{202, 303}},
			},
		},
	}

	text := calendarText(303, true, config, time.Date(2026, 5, 15, 12, 0, 0, 0, loc), loc)
	if !strings.Contains(text, "Ближайшая неделя уборки") {
		t.Fatalf("text = %q, want nearest week section for admin", text)
	}
	if !strings.Contains(text, "@alice (101) + @bob (202)") {
		t.Fatalf("text = %q, want global nearest assignment", text)
	}
	if !strings.Contains(text, "25.05-30.05 — напарник: @bob") {
		t.Fatalf("text = %q, want admin's personal assignment", text)
	}
}

func TestCalendarTextShowsOnlyThreeNextPersonalWeeks(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
			{ID: 303, Username: "charlie", Name: "Charlie"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{101, 303}},
				{WeekStart: "2026-06-01", Users: []int64{101, 202}},
				{WeekStart: "2026-06-08", Users: []int64{101, 303}},
				{WeekStart: "2026-06-15", Users: []int64{101, 202}},
			},
		},
	}

	text := calendarText(101, false, config, time.Date(2026, 5, 15, 12, 0, 0, 0, loc), loc)
	if !strings.Contains(text, "25.05-30.05 — напарник: @charlie") {
		t.Fatalf("text = %q, want first next assignment", text)
	}
	if !strings.Contains(text, "01.06-06.06 — напарник: @bob") {
		t.Fatalf("text = %q, want second next assignment", text)
	}
	if !strings.Contains(text, "08.06-13.06 — напарник: @charlie") {
		t.Fatalf("text = %q, want third next assignment", text)
	}
	if strings.Contains(text, "15.06-20.06") {
		t.Fatalf("text = %q, should limit next assignments to 3", text)
	}
}

func TestCalendarTextShowsNoPersonalSchedule(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	text := calendarText(303, false, config, time.Date(2026, 5, 15, 12, 0, 0, 0, loc), loc)
	if !strings.Contains(text, "пока не назначены") {
		t.Fatalf("text = %q, want no personal schedule message", text)
	}
}

func TestUpcomingCleaningReminderEvents(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	events := upcomingCleaningReminderEvents(config, time.Date(2026, 5, 11, 13, 10, 30, 0, loc), loc, 2)
	if len(events) != 2 {
		t.Fatalf("events length = %d, want 2", len(events))
	}
	if events[0].Reminder.Key != "week_before" {
		t.Fatalf("first event key = %q, want %q", events[0].Reminder.Key, "week_before")
	}
	if events[1].Reminder.Key != "three_days_before" {
		t.Fatalf("second event key = %q, want %q", events[1].Reminder.Key, "three_days_before")
	}
}

func TestCleaningDebugTextGroupsReminderEventsByWeek(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
			{ID: 303, Username: "charlie", Name: "Charlie"},
			{ID: 404, Username: "diana", Name: "Diana"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Features: FeatureConfig{
			CleaningRemindersEnabled: true,
		},
		Cleaning: CleaningConfig{
			Timezone: "Europe/Moscow",
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{303, 404}},
			},
		},
	}

	text := cleaningDebugText(config, time.Date(2026, 5, 15, 0, 0, 0, 0, loc), loc)
	if !strings.Contains(text, "**Неделя 2026-05-18**") {
		t.Fatalf("text = %q, want first week header", text)
	}
	if !strings.Contains(text, "**Неделя 2026-05-25**") {
		t.Fatalf("text = %q, want second week header", text)
	}
	if !strings.Contains(text, "2026-05-15 13:10 — three_days_before — @alice (101) + @bob (202)") {
		t.Fatalf("text = %q, want grouped first week event", text)
	}
	if !strings.Contains(text, "/debug_cleaning send YYYY-MM-DD week_start") {
		t.Fatalf("text = %q, want test send command", text)
	}
}

func TestCleaningReminderTestJobUsesRequesterWhenInPair(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	job, errText := cleaningReminderTestJob(config, "2026-05-18", "week_start", 202, loc)
	if errText != "" {
		t.Fatalf("errText = %q, want empty", errText)
	}
	if job.UserID != 202 || job.PartnerID != 101 {
		t.Fatalf("job = %+v, want requester 202 and partner 101", job)
	}
}

func TestCleaningReminderTestJobFallsBackToFirstPairMember(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	job, errText := cleaningReminderTestJob(config, "2026-05-18", "week_start", 303, loc)
	if errText != "" {
		t.Fatalf("errText = %q, want empty", errText)
	}
	if job.UserID != 101 || job.PartnerID != 202 {
		t.Fatalf("job = %+v, want first pair member 101 and partner 202", job)
	}
}

func TestShiftCleaningScheduleMovesTargetAndFollowingWeeks(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{303, 404}},
				{WeekStart: "2026-06-01", Users: []int64{505, 606}},
			},
		},
	}

	nextConfig, shifts, err := shiftCleaningSchedule(config, "2026-05-25", loc)
	if err != nil {
		t.Fatal(err)
	}

	if len(shifts) != 2 {
		t.Fatalf("shifts length = %d, want 2", len(shifts))
	}
	wantWeeks := []string{"2026-05-18", "2026-06-01", "2026-06-08"}
	for i, want := range wantWeeks {
		if nextConfig.Cleaning.Schedule[i].WeekStart != want {
			t.Fatalf("schedule[%d].WeekStart = %q, want %q", i, nextConfig.Cleaning.Schedule[i].WeekStart, want)
		}
	}
	if config.Cleaning.Schedule[1].WeekStart != "2026-05-25" {
		t.Fatal("original config should not be mutated")
	}
}

func TestShiftCleaningScheduleRequiresExistingWeek(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	if _, _, err := shiftCleaningSchedule(config, "2026-05-25", loc); err == nil {
		t.Fatal("expected missing week error")
	}
}

func TestSwapCleaningUsersSwapsWithReplacingUsersNearestWeek(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{303, 404}},
				{WeekStart: "2026-06-01", Users: []int64{101, 505}},
				{WeekStart: "2026-06-08", Users: []int64{303, 606}},
			},
		},
	}

	nextConfig, changes, err := swapCleaningUsers(config, "2026-05-18", 101, 303, loc)
	if err != nil {
		t.Fatal(err)
	}

	if len(changes) != 2 {
		t.Fatalf("changes length = %d, want 2", len(changes))
	}
	if nextConfig.Cleaning.Schedule[0].Users[0] != 303 {
		t.Fatalf("first week first user = %d, want 303", nextConfig.Cleaning.Schedule[0].Users[0])
	}
	if nextConfig.Cleaning.Schedule[1].Users[0] != 101 {
		t.Fatalf("second week first user = %d, want 101", nextConfig.Cleaning.Schedule[1].Users[0])
	}
	if nextConfig.Cleaning.Schedule[2].Users[0] != 101 {
		t.Fatalf("third week first user = %d, want unchanged 101", nextConfig.Cleaning.Schedule[2].Users[0])
	}
	if nextConfig.Cleaning.Schedule[3].Users[0] != 303 {
		t.Fatalf("fourth week first user = %d, want unchanged 303", nextConfig.Cleaning.Schedule[3].Users[0])
	}
	if config.Cleaning.Schedule[0].Users[0] != 101 {
		t.Fatal("original config should not be mutated")
	}
}

func TestSwapCleaningUsersRejectsReplacingUserWithoutFutureWeek(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
				{WeekStart: "2026-05-25", Users: []int64{404, 505}},
			},
		},
	}

	if _, _, err := swapCleaningUsers(config, "2026-05-18", 101, 303, loc); err == nil {
		t.Fatal("expected missing replacing user week error")
	}
}

func TestSwapCleaningUsersRejectsMissingUsers(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	if _, _, err := swapCleaningUsers(config, "2026-05-18", 303, 404, loc); err == nil {
		t.Fatal("expected missing users error")
	}
}

func TestCleaningReminderPreviewText(t *testing.T) {
	oldStore := store
	store = Store{
		Users: []User{
			{ID: 101, Username: "alice", Name: "Alice"},
			{ID: 202, Username: "bob", Name: "Bob"},
		},
	}
	t.Cleanup(func() {
		store = oldStore
	})

	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	text := cleaningReminderPreviewText(config, "2026-05-18", "week_start", loc)
	if !strings.Contains(text, "Для @alice (101)") {
		t.Fatalf("text = %q, want first user preview", text)
	}
	if !strings.Contains(text, "Для @bob (202)") {
		t.Fatalf("text = %q, want second user preview", text)
	}
	if !strings.Contains(text, "Неделя уборки началась") {
		t.Fatalf("text = %q, want week start reminder text", text)
	}
}

func TestCleaningReminderPreviewTextMentionsRegulationPDF(t *testing.T) {
	loc := mustLocation(t, "Europe/Moscow")
	config := Config{
		Cleaning: CleaningConfig{
			RegulationPDFPath: "cleaning_regulation.pdf",
			Schedule: []CleaningWeek{
				{WeekStart: "2026-05-18", Users: []int64{101, 202}},
			},
		},
	}

	text := cleaningReminderPreviewText(config, "2026-05-18", "week_start", loc)
	if !strings.Contains(text, "PDF регламента будет отправлен отдельным файлом: cleaning_regulation.pdf") {
		t.Fatalf("text = %q, want regulation pdf note", text)
	}
}

func TestCleaningRegulationPDFPathOnlyForWeekStart(t *testing.T) {
	config := Config{
		Cleaning: CleaningConfig{
			RegulationPDFPath: "cleaning_regulation.pdf",
		},
	}

	path, ok := cleaningRegulationPDFPath(CleaningReminderJob{
		Reminder: CleaningReminder{Key: "week_start"},
	}, config)
	if !ok {
		t.Fatal("week_start reminder should include regulation pdf")
	}
	if path != "cleaning_regulation.pdf" {
		t.Fatalf("path = %q, want %q", path, "cleaning_regulation.pdf")
	}

	if _, ok := cleaningRegulationPDFPath(CleaningReminderJob{
		Reminder: CleaningReminder{Key: "day_before"},
	}, config); ok {
		t.Fatal("day_before reminder should not include regulation pdf")
	}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()

	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func keyboardHasButton(keyboard tgbotapi.ReplyKeyboardMarkup, text string) bool {
	for _, row := range keyboard.Keyboard {
		for _, button := range row {
			if button.Text == text {
				return true
			}
		}
	}
	return false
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
