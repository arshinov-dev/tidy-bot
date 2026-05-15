package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const dataFile = "users.json"
const stateFileName = "tidy_state.json"
const configFileName = "config.json"
const envFileName = ".env"
const cleaningScheduleTemplateFileName = "cleaning_schedule_template.xlsx"
const botTokenEnv = "BOT_TOKEN"
const registrationPinEnv = "REGISTRATION_PIN"
const maxAdminLogEntries = 100
const menuButtonCalendar = "Календарь"
const menuButtonHelp = "Помощь"
const menuButtonPhotoReport = "Фотоотчет"
const menuButtonUsers = "Пользователи"
const menuButtonLogs = "Логи"
const menuButtonCleaningDebug = "Отладка уборки"
const menuButtonAdmin = "Админ"

type FeatureConfig struct {
	PinRegistrationEnabled   bool `json:"pin_registration_enabled"`
	CleaningRemindersEnabled bool `json:"cleaning_reminders_enabled"`
}

type CleaningConfig struct {
	Timezone          string         `json:"timezone"`
	RegulationPDFPath string         `json:"regulation_pdf_path"`
	PackageAPDFPath   string         `json:"package_a_pdf_path"`
	PackageBPDFPath   string         `json:"package_b_pdf_path"`
	Schedule          []CleaningWeek `json:"schedule"`
}

type CleaningWeek struct {
	WeekStart string  `json:"week_start"`
	Users     []int64 `json:"users"`
}

type Config struct {
	Admins   []int64        `json:"admins"`
	Features FeatureConfig  `json:"features"`
	Cleaning CleaningConfig `json:"cleaning"`
}

// Структура пользователя
type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"` // @username
	Name     string `json:"name"`     // Имя из Telegram
}

// Хранилище всех пользователей
type Store struct {
	Users []User `json:"users"`
}

type AppState struct {
	SentCleaningReminders      map[string]bool                      `json:"sent_cleaning_reminders"`
	CleaningPackageAssignments map[string]CleaningPackageAssignment `json:"cleaning_package_assignments"`
	CleaningCompletionReports  map[string]CleaningCompletionReport  `json:"cleaning_completion_reports"`
	AdminLogs                  []AdminLogEntry                      `json:"admin_logs"`
}

type AdminLogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
}

type CleaningPackageAssignment struct {
	WeekStart    string                `json:"week_start"`
	UserPackages []CleaningUserPackage `json:"user_packages"`
}

type CleaningUserPackage struct {
	UserID  int64  `json:"user_id"`
	Package string `json:"package"`
}

type CleaningCompletionReport struct {
	WeekStart         string `json:"week_start"`
	UserID            int64  `json:"user_id"`
	Package           string `json:"package"`
	PhotoFileID       string `json:"photo_file_id"`
	PhotoFileUniqueID string `json:"photo_file_unique_id"`
	SubmittedAt       string `json:"submitted_at"`
}

type CleaningReminder struct {
	Key        string
	OffsetDays int
	Hour       int
	Minute     int
}

type CleaningReminderJob struct {
	Reminder      CleaningReminder
	Week          CleaningWeek
	WeekStartDate time.Time
	UserID        int64
	PartnerID     int64
	Package       string
}

var (
	store         Store
	appState      AppState
	currentConfig Config
	mu            sync.Mutex // Защищает store от одновременной записи
	stateMu       sync.Mutex
	configMu      sync.RWMutex
)

var cleaningReminders = []CleaningReminder{
	{Key: "week_before", OffsetDays: -7, Hour: 13, Minute: 10},
	{Key: "three_days_before", OffsetDays: -3, Hour: 13, Minute: 10},
	{Key: "day_before", OffsetDays: -1, Hour: 13, Minute: 10},
	{Key: "week_start", OffsetDays: 0, Hour: 8, Minute: 0},
}

func main() {
	loadEnvFile()
	config := loadConfig()
	setCurrentConfig(config)

	token := os.Getenv(botTokenEnv)
	if token == "" {
		log.Fatalf("\n Ошибка инициализации: токен бота не настроен \n Добавьте %s='ВАШ ТОКЕН' в файл %s или в переменные окружения", botTokenEnv, envFileName)
	}

	registrationPin := strings.TrimSpace(os.Getenv(registrationPinEnv))
	if config.Features.PinRegistrationEnabled && registrationPin == "" {
		log.Fatalf("\n Ошибка инициализации: пин-код регистрации не настроен \n Добавьте %s='ВАШ ПИН-КОД' в файл %s или в переменные окружения", registrationPinEnv, envFileName)
	}

	bot, err := tgbotapi.NewBotAPI(token)
	if err != nil {
		log.Fatalf("Ошибка инициализации: %v", err)
	}

	// Загружаем данные из файла (если есть)
	loadStore()
	loadAppState()
	startCleaningReminderScheduler(bot)
	addAdminLog(
		"INFO",
		"Бот запущен: пользователей %d, админов %d, недель уборки %d",
		userCount(),
		len(config.Admins),
		len(config.Cleaning.Schedule),
	)

	// Запускаем поллинг (бот сам забирает обновления)
	updates := bot.GetUpdatesChan(tgbotapi.NewUpdate(0))

	for update := range updates {
		if update.Message == nil {
			continue
		}

		config := getCurrentConfig()
		if update.Message.Command() == "" {
			handleNonCommandMessage(bot, update.Message, config)
			continue
		}

		if isRegistered(update.Message.From.ID, config) {
			rememberUser(update.Message)
		}

		switch update.Message.Command() {
		case "start":
			registerUser(bot, update.Message, registrationPin, config)
			continue
		}

		if !isRegistered(update.Message.From.ID, config) {
			rejectUnregistered(bot, update.Message, config)
			continue
		}

		switch update.Message.Command() {
		case "calendar":
			showCalendar(bot, update.Message, config)
		case "logs":
			if !isAdmin(update.Message.From.ID, config) {
				rejectNonAdmin(bot, update.Message)
				continue
			}
			showAdminLogs(bot, update.Message, config)
		case "admin":
			if !isAdmin(update.Message.From.ID, config) {
				rejectNonAdmin(bot, update.Message)
				continue
			}
			showAdminTools(bot, update.Message, config)
		case "list":
			if !isAdmin(update.Message.From.ID, config) {
				rejectNonAdmin(bot, update.Message)
				continue
			}
			showUsers(bot, update.Message, config)
		case "debug_cleaning":
			if !isAdmin(update.Message.From.ID, config) {
				rejectNonAdmin(bot, update.Message)
				continue
			}
			showCleaningDebug(bot, update.Message, config)
		case "help":
			showHelp(bot, update.Message, config)
		}
	}
}

func loadEnvFile() {
	envFile, ok := findLocalFile(envFileName)
	if !ok {
		return
	}

	data, err := os.ReadFile(envFile)
	if err != nil {
		log.Printf("Не удалось прочитать %s: %v", envFile, err)
		return
	}

	loaded := make([]string, 0)
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := parseEnvLine(line)
		if !ok {
			continue
		}

		os.Setenv(key, value)
		loaded = append(loaded, key)
	}

	if len(loaded) > 0 {
		log.Printf("Загружены переменные из %s: %s", envFile, strings.Join(loaded, ", "))
	}
}

func loadConfig() Config {
	config := defaultConfig()
	configFile, ok := findLocalFile(configFileName)
	if !ok {
		log.Printf("Файл %s не найден, используются настройки по умолчанию", configFileName)
		return config
	}

	data, err := os.ReadFile(configFile)
	if err != nil {
		log.Fatalf("Не удалось прочитать %s: %v", configFile, err)
	}

	if err := json.Unmarshal(data, &config); err != nil {
		log.Fatalf("Ошибка чтения %s: %v", configFile, err)
	}

	log.Printf(
		"Загружен %s: админов %d, регистрация по PIN: %t, напоминания об уборке: %t",
		configFile,
		len(config.Admins),
		config.Features.PinRegistrationEnabled,
		config.Features.CleaningRemindersEnabled,
	)
	return config
}

func setCurrentConfig(config Config) {
	configMu.Lock()
	defer configMu.Unlock()

	currentConfig = cloneConfig(config)
}

func getCurrentConfig() Config {
	configMu.RLock()
	defer configMu.RUnlock()

	return cloneConfig(currentConfig)
}

func cloneConfig(config Config) Config {
	next := config
	next.Admins = append([]int64(nil), config.Admins...)
	next.Cleaning.Schedule = make([]CleaningWeek, len(config.Cleaning.Schedule))
	for i, week := range config.Cleaning.Schedule {
		next.Cleaning.Schedule[i] = CleaningWeek{
			WeekStart: week.WeekStart,
			Users:     append([]int64(nil), week.Users...),
		}
	}
	return next
}

func saveConfig(config Config) error {
	configFile, ok := findLocalFile(configFileName)
	if !ok {
		configFile = configFileName
	}

	data, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(configFile, data, 0644)
}

func defaultConfig() Config {
	return Config{
		Features: FeatureConfig{
			PinRegistrationEnabled:   true,
			CleaningRemindersEnabled: true,
		},
		Cleaning: CleaningConfig{
			Timezone:        "Europe/Moscow",
			PackageAPDFPath: "reglamentA.pdf",
			PackageBPDFPath: "reglamentB.pdf",
		},
	}
}

func findLocalFile(fileName string) (string, bool) {
	candidates := []string{fileName}
	if exePath, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exePath), fileName))
	}

	seen := make(map[string]bool)
	for _, candidate := range candidates {
		if seen[candidate] {
			continue
		}
		seen[candidate] = true

		info, err := os.Stat(candidate)
		if err != nil {
			if !os.IsNotExist(err) {
				log.Printf("Не удалось проверить %s: %v", candidate, err)
			}
			continue
		}
		if !info.IsDir() {
			return candidate, true
		}
	}

	return "", false
}

func parseEnvLine(line string) (string, string, bool) {
	line = strings.TrimSpace(strings.TrimPrefix(line, "\ufeff"))
	if line == "" || strings.HasPrefix(line, "#") {
		return "", "", false
	}

	if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "export "), "export\t"))
	}
	key, value, ok := strings.Cut(line, "=")
	if !ok {
		return "", "", false
	}

	key = strings.TrimSpace(key)
	if !isValidEnvKey(key) {
		return "", "", false
	}

	value = strings.TrimSpace(value)
	if value == "" {
		return key, "", true
	}

	quote := value[0]
	if quote == '"' || quote == '\'' {
		if end := strings.LastIndexByte(value[1:], quote); end >= 0 {
			return key, value[1 : end+1], true
		}
	}

	if comment := strings.Index(value, " #"); comment >= 0 {
		value = strings.TrimSpace(value[:comment])
	}

	return key, strings.Trim(value, `"'`), true
}

func isValidEnvKey(key string) bool {
	for i, r := range key {
		if r == '_' || ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z') || (i > 0 && '0' <= r && r <= '9') {
			continue
		}
		return false
	}
	return key != ""
}

// Загрузка из файла
func loadStore() {
	data, err := os.ReadFile(dataFile)
	if err != nil {
		return // Файла нет, начинаем с пустого списка
	}
	if err := json.Unmarshal(data, &store); err != nil {
		log.Printf("Ошибка чтения %s: %v", dataFile, err)
	}
}

// Сохранение в файл
func saveStore() {
	data, err := json.MarshalIndent(store, "", "  ")
	if err != nil {
		log.Printf("Ошибка записи: %v", err)
		return
	}
	os.WriteFile(dataFile, data, 0644)
}

func userCount() int {
	mu.Lock()
	defer mu.Unlock()

	return len(store.Users)
}

func loadAppState() {
	stateMu.Lock()
	defer stateMu.Unlock()

	appState = AppState{
		SentCleaningReminders:      make(map[string]bool),
		CleaningPackageAssignments: make(map[string]CleaningPackageAssignment),
		CleaningCompletionReports:  make(map[string]CleaningCompletionReport),
	}

	data, err := os.ReadFile(stateFileName)
	if err != nil {
		return
	}

	if err := json.Unmarshal(data, &appState); err != nil {
		log.Printf("Ошибка чтения %s: %v", stateFileName, err)
		appState.SentCleaningReminders = make(map[string]bool)
		appState.CleaningPackageAssignments = make(map[string]CleaningPackageAssignment)
		appState.CleaningCompletionReports = make(map[string]CleaningCompletionReport)
		return
	}

	if appState.SentCleaningReminders == nil {
		appState.SentCleaningReminders = make(map[string]bool)
	}
	if appState.CleaningPackageAssignments == nil {
		appState.CleaningPackageAssignments = make(map[string]CleaningPackageAssignment)
	}
	if appState.CleaningCompletionReports == nil {
		appState.CleaningCompletionReports = make(map[string]CleaningCompletionReport)
	}
}

func saveAppStateLocked() {
	data, err := json.MarshalIndent(appState, "", "  ")
	if err != nil {
		log.Printf("Ошибка записи состояния: %v", err)
		return
	}
	if err := os.WriteFile(stateFileName, data, 0644); err != nil {
		log.Printf("Ошибка записи %s: %v", stateFileName, err)
	}
}

func addAdminLog(level, format string, args ...any) {
	message := fmt.Sprintf(format, args...)
	log.Printf("[%s] %s", strings.ToUpper(level), message)

	stateMu.Lock()
	defer stateMu.Unlock()

	if appState.SentCleaningReminders == nil {
		appState.SentCleaningReminders = make(map[string]bool)
	}
	if appState.CleaningPackageAssignments == nil {
		appState.CleaningPackageAssignments = make(map[string]CleaningPackageAssignment)
	}
	if appState.CleaningCompletionReports == nil {
		appState.CleaningCompletionReports = make(map[string]CleaningCompletionReport)
	}

	appState.AdminLogs = append(appState.AdminLogs, AdminLogEntry{
		Time:    time.Now().Format("2006-01-02 15:04:05"),
		Level:   strings.ToUpper(level),
		Message: message,
	})
	if len(appState.AdminLogs) > maxAdminLogEntries {
		appState.AdminLogs = appState.AdminLogs[len(appState.AdminLogs)-maxAdminLogEntries:]
	}
	saveAppStateLocked()
}

func adminLogEntries(limit int) []AdminLogEntry {
	stateMu.Lock()
	defer stateMu.Unlock()

	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}
	if limit > len(appState.AdminLogs) {
		limit = len(appState.AdminLogs)
	}

	start := len(appState.AdminLogs) - limit
	entries := make([]AdminLogEntry, limit)
	copy(entries, appState.AdminLogs[start:])
	return entries
}

func isAdmin(userID int64, config Config) bool {
	for _, adminID := range config.Admins {
		if adminID == userID {
			return true
		}
	}
	return false
}

func isRegistered(userID int64, config Config) bool {
	if isAdmin(userID, config) {
		return true
	}

	mu.Lock()
	defer mu.Unlock()

	for _, u := range store.Users {
		if u.ID == userID {
			return true
		}
	}
	return false
}

func isValidPin(got, want string) bool {
	got = strings.TrimSpace(got)
	if len(got) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}

func rejectUnregistered(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	text := "Сначала зарегистрируйтесь: /start"
	if config.Features.PinRegistrationEnabled {
		text = "Сначала зарегистрируйтесь: /start <код>"
	}
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, text))
}

func rejectNonAdmin(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Эта команда доступна только администратору."))
}

func sendMenuMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, text string, config Config) {
	message := menuMessage(msg.Chat.ID, msg.From.ID, text, config)
	bot.Send(message)
}

func menuMessage(chatID, userID int64, text string, config Config) tgbotapi.MessageConfig {
	message := tgbotapi.NewMessage(chatID, text)
	if isRegistered(userID, config) {
		message.ReplyMarkup = mainMenuKeyboard(isAdmin(userID, config))
	}
	return message
}

func registeredMenuMessage(chatID int64, text string, admin bool) tgbotapi.MessageConfig {
	message := tgbotapi.NewMessage(chatID, text)
	message.ReplyMarkup = mainMenuKeyboard(admin)
	return message
}

func mainMenuKeyboard(admin bool) tgbotapi.ReplyKeyboardMarkup {
	rows := [][]tgbotapi.KeyboardButton{
		{
			{Text: menuButtonCalendar},
			{Text: menuButtonHelp},
		},
		{
			{Text: menuButtonPhotoReport},
		},
	}

	if admin {
		rows = append(rows,
			[]tgbotapi.KeyboardButton{
				{Text: menuButtonUsers},
				{Text: menuButtonLogs},
			},
			[]tgbotapi.KeyboardButton{
				{Text: menuButtonCleaningDebug},
				{Text: menuButtonAdmin},
			},
		)
	}

	keyboard := tgbotapi.NewReplyKeyboard(rows...)
	keyboard.InputFieldPlaceholder = "Выберите действие"
	return keyboard
}

// Регистрация пользователя
func registerUser(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, registrationPin string, config Config) {
	admin := isAdmin(msg.From.ID, config)

	mu.Lock()
	defer mu.Unlock()

	// Проверяем, нет ли уже такого ID
	for i, u := range store.Users {
		if u.ID == msg.From.ID {
			if updateUserFromMessage(&store.Users[i], msg) {
				saveStore()
				addAdminLog("INFO", "Профиль пользователя обновлен: %s", formatUserWithID(store.Users[i]))
			}
			if admin {
				bot.Send(registeredMenuMessage(msg.Chat.ID, "Вы администратор. Информация обновлена.", admin))
				return
			}
			bot.Send(registeredMenuMessage(msg.Chat.ID, "Вы уже зарегистрированы.", admin))
			return
		}
	}

	if !admin && !canRegister(msg.CommandArguments(), registrationPin, config) {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Неверный код регистрации. Используйте: /start <код>"))
		return
	}

	// Добавляем нового
	store.Users = append(store.Users, userFromMessage(msg))
	saveStore()

	if admin {
		addAdminLog("INFO", "Администратор сохранен в users.json: %s", formatUserWithID(store.Users[len(store.Users)-1]))
		bot.Send(registeredMenuMessage(msg.Chat.ID, "Вы администратор. Информация сохранена.", admin))
		return
	}
	addAdminLog("INFO", "Пользователь зарегистрирован: %s", formatUserWithID(store.Users[len(store.Users)-1]))
	bot.Send(registeredMenuMessage(msg.Chat.ID, "Регистрация прошла успешно. Меню уже доступно внизу чата.", admin))
}

func canRegister(commandArguments, registrationPin string, config Config) bool {
	return !config.Features.PinRegistrationEnabled || isValidPin(commandArguments, registrationPin)
}

func userFromMessage(msg *tgbotapi.Message) User {
	return User{
		ID:       msg.From.ID,
		Username: msg.From.UserName,
		Name:     msg.From.FirstName,
	}
}

func updateUserFromMessage(user *User, msg *tgbotapi.Message) bool {
	next := userFromMessage(msg)
	if user.Username == next.Username && user.Name == next.Name {
		return false
	}

	user.Username = next.Username
	user.Name = next.Name
	return true
}

func rememberUser(msg *tgbotapi.Message) {
	mu.Lock()
	defer mu.Unlock()

	for i, u := range store.Users {
		if u.ID == msg.From.ID {
			if updateUserFromMessage(&store.Users[i], msg) {
				saveStore()
				addAdminLog("INFO", "Профиль пользователя обновлен: %s", formatUserWithID(store.Users[i]))
			}
			return
		}
	}

	store.Users = append(store.Users, userFromMessage(msg))
	saveStore()
	addAdminLog("INFO", "Пользователь сохранен: %s", formatUserWithID(store.Users[len(store.Users)-1]))
}

func handleNonCommandMessage(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	if !isRegistered(msg.From.ID, config) {
		rejectUnregistered(bot, msg, config)
		return
	}

	rememberUser(msg)
	if handleAdminDocument(bot, msg, config) {
		return
	}
	if handleMenuButton(bot, msg, config) {
		return
	}
	if len(msg.Photo) == 0 {
		return
	}
	handleCleaningCompletionPhoto(bot, msg, config)
}

func handleMenuButton(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) bool {
	switch strings.TrimSpace(msg.Text) {
	case menuButtonCalendar:
		showCalendar(bot, msg, config)
	case menuButtonHelp:
		showHelp(bot, msg, config)
	case menuButtonPhotoReport:
		sendMenuMessage(bot, msg, photoReportInstructionText(), config)
	case menuButtonUsers:
		if !isAdmin(msg.From.ID, config) {
			rejectNonAdmin(bot, msg)
			return true
		}
		showUsers(bot, msg, config)
	case menuButtonLogs:
		if !isAdmin(msg.From.ID, config) {
			rejectNonAdmin(bot, msg)
			return true
		}
		showAdminLogs(bot, msg, config)
	case menuButtonCleaningDebug:
		if !isAdmin(msg.From.ID, config) {
			rejectNonAdmin(bot, msg)
			return true
		}
		showCleaningDebug(bot, msg, config)
	case menuButtonAdmin:
		if !isAdmin(msg.From.ID, config) {
			rejectNonAdmin(bot, msg)
			return true
		}
		sendMenuMessage(bot, msg, adminToolsUsage(), config)
	default:
		return false
	}
	return true
}

func handleAdminDocument(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) bool {
	if msg.Document == nil || !isAdmin(msg.From.ID, config) {
		return false
	}

	args, ok := adminArgsFromCaption(msg.Caption)
	if !ok || len(args) == 0 || args[0] != "import_schedule" {
		return false
	}

	if !hasConfirm(args) {
		sendMenuMessage(bot, msg, adminConfirmText("/admin import_schedule confirm"), config)
		return true
	}

	importCleaningScheduleCommand(bot, msg, config)
	return true
}

func adminArgsFromCaption(caption string) ([]string, bool) {
	fields := strings.Fields(caption)
	if len(fields) == 0 {
		return nil, false
	}

	command := strings.TrimPrefix(fields[0], "/")
	if at := strings.Index(command, "@"); at >= 0 {
		command = command[:at]
	}
	if command != "admin" {
		return nil, false
	}
	return fields[1:], true
}

func photoReportInstructionText() string {
	return strings.Join([]string{
		"Фотоотчет",
		"После уборки отправьте сюда фото заполненного листка с галочками, датой и подписью.",
		"Бот примет фото только в вашу активную неделю уборки и отправит его администраторам.",
	}, "\n")
}

func handleCleaningCompletionPhoto(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	loc := cleaningLocation(config)
	assignment, ok := activeCleaningAssignmentForUser(config, msg.From.ID, time.Now().In(loc), loc)
	if !ok {
		sendMenuMessage(bot, msg, "Фото получено, но сейчас у вас нет активной недели уборки. Если это отчет за другую неделю, отправьте его администратору.", config)
		return
	}

	job := withCleaningPackage(CleaningReminderJob{
		Reminder:      CleaningReminder{Key: "week_start"},
		Week:          assignment.Week,
		WeekStartDate: assignment.WeekStartDate,
		UserID:        msg.From.ID,
	})
	photo := largestPhoto(msg.Photo)
	report := CleaningCompletionReport{
		WeekStart:         assignment.Week.WeekStart,
		UserID:            msg.From.ID,
		Package:           job.Package,
		PhotoFileID:       photo.FileID,
		PhotoFileUniqueID: photo.FileUniqueID,
		SubmittedAt:       time.Now().In(loc).Format("2006-01-02 15:04:05"),
	}
	recordCleaningCompletionReport(report)
	notifyAdminsCleaningCompletionPhoto(bot, msg, config, assignment, report)

	addAdminLog("INFO", "Фото отчета уборки принято: неделя %s, пользователь %s, пакет %s", assignment.Week.WeekStart, formatUserByID(msg.From.ID), report.Package)
	sendMenuMessage(bot, msg, strings.Join([]string{
		"Фото отчета принято.",
		fmt.Sprintf("Неделя: %s.", cleaningWeekRange(assignment.WeekStartDate)),
		fmt.Sprintf("Пакет: %s.", cleaningPackageName(report.Package)),
		"Администраторы получили фото для проверки.",
	}, "\n"), config)
}

func largestPhoto(photos []tgbotapi.PhotoSize) tgbotapi.PhotoSize {
	largest := photos[0]
	for _, photo := range photos[1:] {
		if photo.Width*photo.Height > largest.Width*largest.Height {
			largest = photo
		}
	}
	return largest
}

func recordCleaningCompletionReport(report CleaningCompletionReport) {
	stateMu.Lock()
	defer stateMu.Unlock()

	if appState.CleaningCompletionReports == nil {
		appState.CleaningCompletionReports = make(map[string]CleaningCompletionReport)
	}
	appState.CleaningCompletionReports[cleaningCompletionReportKey(report.WeekStart, report.UserID)] = report
	saveAppStateLocked()
}

func cleaningCompletionReportKey(weekStart string, userID int64) string {
	return fmt.Sprintf("%s:%d", weekStart, userID)
}

func notifyAdminsCleaningCompletionPhoto(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config, assignment CleaningAssignment, report CleaningCompletionReport) {
	if len(config.Admins) == 0 {
		addAdminLog("WARN", "Фото отчета уборки принято, но администраторы не настроены: неделя %s, пользователь %d", assignment.Week.WeekStart, msg.From.ID)
		return
	}

	for _, adminID := range config.Admins {
		photo := tgbotapi.NewPhoto(adminID, tgbotapi.FileID(report.PhotoFileID))
		photo.Caption = strings.Join([]string{
			"Отчет по уборке",
			fmt.Sprintf("Неделя: %s.", cleaningWeekRange(assignment.WeekStartDate)),
			fmt.Sprintf("Пользователь: %s.", formatUserByID(msg.From.ID)),
			fmt.Sprintf("Пакет: %s.", cleaningPackageName(report.Package)),
			fmt.Sprintf("Отправлено: %s.", report.SubmittedAt),
		}, "\n")
		if _, err := bot.Send(photo); err != nil {
			log.Printf("Не удалось отправить фото отчета уборки админу %d: %v", adminID, err)
			addAdminLog("WARN", "Не удалось отправить фото отчета уборки админу %d", adminID)
		}
	}
}

func startCleaningReminderScheduler(bot *tgbotapi.BotAPI) {
	go func() {
		checkCleaningReminderScheduler(bot, time.Now())

		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()

		for now := range ticker.C {
			checkCleaningReminderScheduler(bot, now)
		}
	}()
}

func checkCleaningReminderScheduler(bot *tgbotapi.BotAPI, now time.Time) {
	config := getCurrentConfig()
	if !config.Features.CleaningRemindersEnabled {
		return
	}

	if len(config.Cleaning.Schedule) == 0 {
		return
	}

	loc, err := time.LoadLocation(config.Cleaning.Timezone)
	if err != nil {
		log.Printf("Не удалось загрузить timezone %q, используется локальное время: %v", config.Cleaning.Timezone, err)
		addAdminLog("WARN", "Не удалось загрузить timezone %q, используется локальное время", config.Cleaning.Timezone)
		loc = time.Local
	}

	checkAndSendCleaningReminders(bot, config, now.In(loc), loc)
}

func checkAndSendCleaningReminders(bot *tgbotapi.BotAPI, config Config, now time.Time, loc *time.Location) {
	for _, job := range dueCleaningReminderJobs(config, now, loc) {
		sendCleaningReminder(bot, job, config)
	}
}

func dueCleaningReminderJobs(config Config, now time.Time, loc *time.Location) []CleaningReminderJob {
	jobs := make([]CleaningReminderJob, 0)
	for _, week := range config.Cleaning.Schedule {
		if len(week.Users) != 2 {
			continue
		}

		weekStart, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err != nil {
			continue
		}

		for _, reminder := range cleaningReminders {
			reminderTime := weekStart.AddDate(0, 0, reminder.OffsetDays).
				Add(time.Duration(reminder.Hour)*time.Hour + time.Duration(reminder.Minute)*time.Minute)
			if !sameMinute(now, reminderTime) {
				continue
			}

			jobs = append(jobs,
				CleaningReminderJob{
					Reminder:      reminder,
					Week:          week,
					WeekStartDate: weekStart,
					UserID:        week.Users[0],
					PartnerID:     week.Users[1],
				},
				CleaningReminderJob{
					Reminder:      reminder,
					Week:          week,
					WeekStartDate: weekStart,
					UserID:        week.Users[1],
					PartnerID:     week.Users[0],
				},
			)
		}
	}
	return jobs
}

func sameMinute(a, b time.Time) bool {
	return a.Year() == b.Year() &&
		a.Month() == b.Month() &&
		a.Day() == b.Day() &&
		a.Hour() == b.Hour() &&
		a.Minute() == b.Minute()
}

func sendCleaningReminder(bot *tgbotapi.BotAPI, job CleaningReminderJob, config Config) {
	key := cleaningReminderStateKey(job)
	if cleaningReminderSent(key) {
		return
	}

	job = withCleaningPackage(job)
	if _, err := bot.Send(menuMessage(job.UserID, job.UserID, cleaningReminderText(job), config)); err != nil {
		log.Printf("Не удалось отправить напоминание об уборке пользователю %d: %v", job.UserID, err)
		addAdminLog("WARN", "Не удалось отправить напоминание %s за неделю %s пользователю %d", job.Reminder.Key, job.Week.WeekStart, job.UserID)
		return
	}

	addAdminLog("INFO", "Напоминание отправлено: %s, неделя %s, получатель %s", job.Reminder.Key, job.Week.WeekStart, formatUserByID(job.UserID))
	sendCleaningPackagePDF(bot, job.UserID, job, config)
	markCleaningReminderSent(key)
}

func sendCleaningPackagePDF(bot *tgbotapi.BotAPI, chatID int64, job CleaningReminderJob, config Config) {
	path, caption, ok := cleaningPackagePDFPath(job, config)
	if !ok {
		sendCleaningRegulationPDF(bot, chatID, job, config)
		return
	}

	if _, err := os.Stat(path); err != nil {
		log.Printf("Не удалось найти PDF пакета уборки %s: %v", path, err)
		addAdminLog("WARN", "PDF пакета уборки не найден: %s", path)
		return
	}

	document := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(path))
	document.Caption = caption
	if _, err := bot.Send(document); err != nil {
		log.Printf("Не удалось отправить PDF пакета уборки пользователю %d: %v", chatID, err)
		addAdminLog("WARN", "Не удалось отправить PDF пакета уборки пользователю %d", chatID)
		return
	}
	addAdminLog("INFO", "PDF пакета уборки %s отправлен пользователю %d", job.Package, chatID)
}

func sendCleaningRegulationPDF(bot *tgbotapi.BotAPI, chatID int64, job CleaningReminderJob, config Config) {
	path, ok := cleaningRegulationPDFPath(job, config)
	if !ok {
		return
	}

	if _, err := os.Stat(path); err != nil {
		log.Printf("Не удалось найти PDF регламента уборки %s: %v", path, err)
		addAdminLog("WARN", "PDF регламента уборки не найден: %s", path)
		return
	}

	document := tgbotapi.NewDocument(chatID, tgbotapi.FilePath(path))
	document.Caption = "Регламент уборки студии"
	if _, err := bot.Send(document); err != nil {
		log.Printf("Не удалось отправить PDF регламента уборки пользователю %d: %v", chatID, err)
		addAdminLog("WARN", "Не удалось отправить PDF регламента уборки пользователю %d", chatID)
		return
	}
	addAdminLog("INFO", "PDF регламента уборки отправлен пользователю %d", chatID)
}

func cleaningPackagePDFPath(job CleaningReminderJob, config Config) (string, string, bool) {
	if job.Reminder.Key != "week_start" {
		return "", "", false
	}

	switch job.Package {
	case "A":
		path := strings.TrimSpace(config.Cleaning.PackageAPDFPath)
		if path == "" {
			return "", "", false
		}
		return path, "Пакет уборки A", true
	case "B":
		path := strings.TrimSpace(config.Cleaning.PackageBPDFPath)
		if path == "" {
			return "", "", false
		}
		return path, "Пакет уборки B", true
	default:
		return "", "", false
	}
}

func cleaningRegulationPDFPath(job CleaningReminderJob, config Config) (string, bool) {
	if job.Reminder.Key != "week_start" {
		return "", false
	}

	path := strings.TrimSpace(config.Cleaning.RegulationPDFPath)
	if path == "" {
		return "", false
	}
	return path, true
}

func withCleaningPackage(job CleaningReminderJob) CleaningReminderJob {
	if job.Reminder.Key != "week_start" {
		return job
	}

	assignment := getOrCreateCleaningPackageAssignment(job.Week)
	if packageKey, ok := cleaningPackageForUser(assignment, job.UserID); ok {
		job.Package = packageKey
	}
	return job
}

func withPreviewCleaningPackage(job CleaningReminderJob) CleaningReminderJob {
	if job.Reminder.Key != "week_start" {
		return job
	}

	assignment, ok := existingCleaningPackageAssignment(job.Week)
	if !ok {
		assignment = newCleaningPackageAssignment(job.Week, false)
	}
	if packageKey, ok := cleaningPackageForUser(assignment, job.UserID); ok {
		job.Package = packageKey
	}
	return job
}

func getOrCreateCleaningPackageAssignment(week CleaningWeek) CleaningPackageAssignment {
	stateMu.Lock()
	defer stateMu.Unlock()

	if appState.CleaningPackageAssignments == nil {
		appState.CleaningPackageAssignments = make(map[string]CleaningPackageAssignment)
	}

	if assignment, ok := appState.CleaningPackageAssignments[week.WeekStart]; ok && cleaningPackageAssignmentMatchesWeek(assignment, week) {
		return assignment
	}

	assignment := newCleaningPackageAssignment(week, randomCleaningPackageFlip())
	appState.CleaningPackageAssignments[week.WeekStart] = assignment
	saveAppStateLocked()
	return assignment
}

func existingCleaningPackageAssignment(week CleaningWeek) (CleaningPackageAssignment, bool) {
	stateMu.Lock()
	defer stateMu.Unlock()

	assignment, ok := appState.CleaningPackageAssignments[week.WeekStart]
	if !ok || !cleaningPackageAssignmentMatchesWeek(assignment, week) {
		return CleaningPackageAssignment{}, false
	}
	return assignment, true
}

func newCleaningPackageAssignment(week CleaningWeek, flip bool) CleaningPackageAssignment {
	assignment := CleaningPackageAssignment{
		WeekStart: week.WeekStart,
	}
	if len(week.Users) != 2 {
		return assignment
	}

	firstPackage := "A"
	secondPackage := "B"
	if flip {
		firstPackage, secondPackage = secondPackage, firstPackage
	}

	assignment.UserPackages = []CleaningUserPackage{
		{UserID: week.Users[0], Package: firstPackage},
		{UserID: week.Users[1], Package: secondPackage},
	}
	return assignment
}

func randomCleaningPackageFlip() bool {
	value, err := rand.Int(rand.Reader, big.NewInt(2))
	if err != nil {
		return time.Now().UnixNano()%2 == 0
	}
	return value.Int64() == 1
}

func cleaningPackageAssignmentMatchesWeek(assignment CleaningPackageAssignment, week CleaningWeek) bool {
	if assignment.WeekStart != week.WeekStart || len(week.Users) != 2 || len(assignment.UserPackages) != 2 {
		return false
	}

	for _, userID := range week.Users {
		if _, ok := cleaningPackageForUser(assignment, userID); !ok {
			return false
		}
	}
	return true
}

func cleaningPackageForUser(assignment CleaningPackageAssignment, userID int64) (string, bool) {
	for _, userPackage := range assignment.UserPackages {
		if userPackage.UserID == userID {
			return userPackage.Package, true
		}
	}
	return "", false
}

func cleaningPackageName(packageKey string) string {
	switch packageKey {
	case "A":
		return "Пакет A"
	case "B":
		return "Пакет B"
	default:
		return packageKey
	}
}

func cleaningReminderStateKey(job CleaningReminderJob) string {
	return fmt.Sprintf("%s:%s:%d", job.Week.WeekStart, job.Reminder.Key, job.UserID)
}

func cleaningReminderSent(key string) bool {
	stateMu.Lock()
	defer stateMu.Unlock()

	return appState.SentCleaningReminders[key]
}

func markCleaningReminderSent(key string) {
	stateMu.Lock()
	defer stateMu.Unlock()

	if appState.SentCleaningReminders == nil {
		appState.SentCleaningReminders = make(map[string]bool)
	}
	appState.SentCleaningReminders[key] = true
	saveAppStateLocked()
}

func cleaningReminderText(job CleaningReminderJob) string {
	weekRange := cleaningWeekRange(job.WeekStartDate)
	partner := formatUserForUserMessage(job.PartnerID)

	switch job.Reminder.Key {
	case "week_before":
		return strings.Join([]string{
			"Напоминание об уборке",
			fmt.Sprintf("Через неделю ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
			"Выберите день с понедельника по субботу и договоритесь о времени уборки по регламенту.",
		}, "\n")
	case "three_days_before":
		return strings.Join([]string{
			"Напоминание об уборке",
			fmt.Sprintf("Через 3 дня начнется ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
			"Не забудьте выбрать день уборки с понедельника по субботу.",
		}, "\n")
	case "day_before":
		return strings.Join([]string{
			"Напоминание об уборке",
			fmt.Sprintf("Завтра начинается ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
			"Если еще не договорились о дне и времени, самое время это сделать.",
		}, "\n")
	case "week_start":
		lines := []string{
			"Неделя уборки началась",
			fmt.Sprintf("Ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
		}
		if job.Package != "" {
			lines = append(lines, fmt.Sprintf("Ваш пакет уборки: %s.", cleaningPackageName(job.Package)))
		}
		lines = append(lines,
			"Согласуйте время с напарником и уберите студию по своему пакету в один из дней с понедельника по субботу.",
			"После уборки отправьте в этот чат фото заполненного листка с галочками, датой и подписью.",
		)
		return strings.Join(lines, "\n")
	default:
		return strings.Join([]string{
			"Напоминание об уборке",
			fmt.Sprintf("Ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
		}, "\n")
	}
}

func cleaningWeekRange(weekStart time.Time) string {
	weekEnd := weekStart.AddDate(0, 0, 5)
	return fmt.Sprintf("%s-%s", weekStart.Format("02.01"), weekEnd.Format("02.01"))
}

func formatUserByID(userID int64) string {
	mu.Lock()
	defer mu.Unlock()

	for _, u := range store.Users {
		if u.ID == userID {
			return formatUserWithID(u)
		}
	}
	return fmt.Sprintf("ID %d", userID)
}

func formatUserForUserMessage(userID int64) string {
	mu.Lock()
	defer mu.Unlock()

	for _, u := range store.Users {
		if u.ID == userID {
			if u.Username != "" {
				return "@" + u.Username
			}
			if u.Name != "" {
				return u.Name
			}
			break
		}
	}
	return fmt.Sprintf("ID %d", userID)
}

func showCalendar(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	loc := cleaningLocation(config)
	sendMenuMessage(bot, msg, calendarText(msg.From.ID, isAdmin(msg.From.ID, config), config, time.Now().In(loc), loc), config)
}

func calendarText(userID int64, admin bool, config Config, now time.Time, loc *time.Location) string {
	assignments := upcomingCleaningAssignments(config, now, loc)
	if len(assignments) == 0 {
		return "Расписание уборок пока пустое."
	}

	var sb strings.Builder
	sb.WriteString("Календарь уборки\n\n")

	if admin {
		sb.WriteString("Ближайшая неделя уборки:\n")
		sb.WriteString("• ")
		sb.WriteString(formatCleaningAssignment(assignments[0]))
		sb.WriteString("\n\n")
	}

	personalAssignments := personalCleaningAssignments(assignments, userID)
	if len(personalAssignments) == 0 {
		sb.WriteString("Ваша неделя уборки:\n")
		sb.WriteString("пока не назначена\n\n")
		sb.WriteString("Ваши следующие недели:\n")
		sb.WriteString("пока не назначены")
		return sb.String()
	}

	sb.WriteString("Ваша неделя уборки:\n")
	sb.WriteString("• ")
	sb.WriteString(formatPersonalCleaningAssignment(personalAssignments[0], userID))
	sb.WriteString("\n\nВаши следующие недели:\n")

	nextAssignments := personalAssignments[1:]
	if len(nextAssignments) > 3 {
		nextAssignments = nextAssignments[:3]
	}

	if len(nextAssignments) == 0 {
		sb.WriteString("других назначений пока нет\n")
	} else {
		for _, assignment := range nextAssignments {
			sb.WriteString("• ")
			sb.WriteString(formatPersonalCleaningAssignment(assignment, userID))
			sb.WriteString("\n")
		}
	}

	return strings.TrimRight(sb.String(), "\n")
}

func showCleaningDebug(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	loc := cleaningLocation(config)
	args := strings.Fields(msg.CommandArguments())

	if len(args) == 0 {
		sendMenuMessage(bot, msg, cleaningDebugText(config, time.Now().In(loc), loc), config)
		return
	}

	if len(args) == 3 && args[0] == "preview" {
		sendMenuMessage(bot, msg, cleaningReminderPreviewText(config, args[1], args[2], loc), config)
		return
	}

	if len(args) == 3 && args[0] == "send" {
		sendCleaningReminderTest(bot, msg, config, args[1], args[2], loc)
		return
	}

	if len(args) == 2 && args[0] == "shift" {
		shiftCleaningScheduleCommand(bot, msg, args[1], loc)
		return
	}

	if len(args) == 4 && args[0] == "swap" {
		swapCleaningUsersCommand(bot, msg, args[1], args[2], args[3], loc)
		return
	}

	sendMenuMessage(bot, msg, cleaningDebugUsage(), config)
}

func showAdminLogs(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	limit := 20
	args := strings.Fields(msg.CommandArguments())
	if len(args) > 0 {
		if parsed, err := strconv.Atoi(args[0]); err == nil {
			limit = parsed
		}
	}

	sendMenuMessage(bot, msg, adminLogsText(limit), config)
}

func showAdminTools(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	args := strings.Fields(msg.CommandArguments())
	if len(args) == 0 {
		sendMenuMessage(bot, msg, adminToolsUsage(), config)
		return
	}

	switch args[0] {
	case "reset_users_except_me":
		if !hasConfirm(args) {
			sendMenuMessage(bot, msg, adminConfirmText("/admin reset_users_except_me confirm"), config)
			return
		}
		resetUsersExceptMeCommand(bot, msg, config)
	case "reset_users":
		if !hasConfirm(args) {
			sendMenuMessage(bot, msg, adminConfirmText("/admin reset_users confirm"), config)
			return
		}
		resetAllUsersCommand(bot, msg, config)
	case "reset_schedule":
		if !hasConfirm(args) {
			sendMenuMessage(bot, msg, adminConfirmText("/admin reset_schedule confirm"), config)
			return
		}
		resetCleaningScheduleCommand(bot, msg, config)
	case "remove_user":
		removeUserCommand(bot, msg, args, config)
	case "generate_schedule":
		generateCleaningScheduleCommand(bot, msg, args, config)
	case "export_schedule":
		exportCleaningScheduleCommand(bot, msg, config)
	case "import_schedule":
		if !hasConfirm(args) {
			sendMenuMessage(bot, msg, adminConfirmText("/admin import_schedule confirm"), config)
			return
		}
		importCleaningScheduleCommand(bot, msg, config)
	default:
		sendMenuMessage(bot, msg, adminToolsUsage(), config)
	}
}

func adminToolsUsage() string {
	return strings.Join([]string{
		"Админские команды:",
		"/admin reset_users_except_me confirm — сбросить всех пользователей, кроме себя",
		"/admin reset_users confirm — сбросить всех пользователей",
		"/admin remove_user USER_ID confirm — удалить пользователя и заменить его в расписании",
		"/admin generate_schedule YYYY-MM-DD WEEKS confirm — сгенерировать недели уборки",
		"/admin generate_schedule YYYY-MM-DD WEEKS replace confirm — пересобрать расписание с даты",
		"/admin reset_schedule confirm — сбросить все недели уборки",
		"/admin export_schedule — выгрузить расписание в Excel",
		"/admin import_schedule confirm — импортировать расписание из Excel",
		"",
		"Для импорта отправьте .xlsx файлом с подписью /admin import_schedule confirm или ответьте этой командой на Excel-файл.",
	}, "\n")
}

func adminConfirmText(command string) string {
	return strings.Join([]string{
		"Это действие изменит локальные данные бота.",
		"Для подтверждения отправьте:",
		command,
	}, "\n")
}

func hasConfirm(args []string) bool {
	for _, arg := range args[1:] {
		if arg == "confirm" {
			return true
		}
	}
	return false
}

func resetUsersExceptMeCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	removed := resetUsersExcept(userFromMessage(msg))
	addAdminLog("WARN", "Админ %d сбросил пользователей, кроме себя: удалено %d", msg.From.ID, removed)
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Пользователи сброшены, кроме вас. Удалено: %d.", removed), config)
}

func resetAllUsersCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	removed := resetAllUsers()
	addAdminLog("WARN", "Админ %d сбросил всех пользователей: удалено %d", msg.From.ID, removed)
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Все пользователи сброшены. Удалено: %d.", removed), config)
}

func resetUsersExcept(user User) int {
	mu.Lock()
	defer mu.Unlock()

	removed := len(store.Users)
	for _, current := range store.Users {
		if current.ID == user.ID {
			removed--
			break
		}
	}
	store.Users = []User{user}
	saveStore()
	return removed
}

func resetAllUsers() int {
	mu.Lock()
	defer mu.Unlock()

	removed := len(store.Users)
	store.Users = nil
	saveStore()
	return removed
}

type CleaningUserRemovalResult struct {
	RemovedUser User
	UserRemoved bool
	Changes     []CleaningWeekChange
}

type userIDPicker func([]int64) (int64, error)

func removeUserCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, args []string, config Config) {
	if len(args) < 2 {
		sendMenuMessage(bot, msg, "Используйте: /admin remove_user USER_ID confirm", config)
		return
	}

	userID, err := strconv.ParseInt(args[1], 10, 64)
	if err != nil {
		sendMenuMessage(bot, msg, "Неверный USER_ID. Используйте числовой Telegram ID.", config)
		return
	}

	if !hasConfirm(args) {
		sendMenuMessage(bot, msg, adminConfirmText(fmt.Sprintf("/admin remove_user %d confirm", userID)), config)
		return
	}

	users := usersSnapshot()
	nextConfig, nextUsers, result, err := removeUserFromData(config, users, userID, randomUserID, cleaningLocation(config))
	if err != nil {
		sendMenuMessage(bot, msg, err.Error(), config)
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), config)
		addAdminLog("WARN", "Не удалось сохранить config.json после remove_user %d", userID)
		return
	}

	replaceUsers(nextUsers)
	setCurrentConfig(nextConfig)
	notifyCleaningUserRemoval(bot, result.Changes)

	removedText := formatUserWithID(result.RemovedUser)
	if !result.UserRemoved {
		removedText = fmt.Sprintf("ID %d", userID)
	}
	addAdminLog("WARN", "Админ %d удалил пользователя %s: замен в расписании %d", msg.From.ID, removedText, len(result.Changes))
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Пользователь удален: %s. Замен в расписании: %d.", removedText, len(result.Changes)), nextConfig)
}

func usersSnapshot() []User {
	mu.Lock()
	defer mu.Unlock()

	users := make([]User, len(store.Users))
	copy(users, store.Users)
	return users
}

func replaceUsers(users []User) {
	mu.Lock()
	defer mu.Unlock()

	store.Users = append([]User(nil), users...)
	saveStore()
}

func removeUserFromData(config Config, users []User, userID int64, pick userIDPicker, loc *time.Location) (Config, []User, CleaningUserRemovalResult, error) {
	if pick == nil {
		pick = randomUserID
	}

	result := CleaningUserRemovalResult{
		RemovedUser: User{ID: userID},
	}

	nextUsers := make([]User, 0, len(users))
	candidateIDs := make([]int64, 0, len(users))
	seenCandidate := make(map[int64]bool)
	for _, user := range users {
		if user.ID == userID {
			result.RemovedUser = user
			result.UserRemoved = true
			continue
		}
		nextUsers = append(nextUsers, user)
		if !seenCandidate[user.ID] {
			candidateIDs = append(candidateIDs, user.ID)
			seenCandidate[user.ID] = true
		}
	}
	sort.Slice(candidateIDs, func(i, j int) bool {
		return candidateIDs[i] < candidateIDs[j]
	})

	nextConfig := cloneConfig(config)
	foundInSchedule := false
	for i := range nextConfig.Cleaning.Schedule {
		week := &nextConfig.Cleaning.Schedule[i]
		if !cleaningWeekHasUser(*week, userID) {
			continue
		}

		foundInSchedule = true
		if len(week.Users) != 2 {
			return config, users, result, fmt.Errorf("Неделя уборки %s должна содержать двух пользователей.", week.WeekStart)
		}

		weekDate, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err != nil {
			return config, users, result, fmt.Errorf("Неверная дата недели %q в расписании.", week.WeekStart)
		}

		candidates := replacementCandidates(candidateIDs, week.Users)
		if len(candidates) == 0 {
			return config, users, result, fmt.Errorf("Не хватает зарегистрированных пользователей для замены %d на неделе %s.", userID, week.WeekStart)
		}

		replacementID, err := pick(candidates)
		if err != nil {
			return config, users, result, err
		}
		if !containsUserID(candidates, replacementID) {
			return config, users, result, fmt.Errorf("Выбранный заменяющий пользователь %d недоступен для недели %s.", replacementID, week.WeekStart)
		}

		oldWeek := cloneCleaningWeek(*week)
		replaceCleaningUser(week, userID, replacementID)
		result.Changes = append(result.Changes, CleaningWeekChange{
			OldWeek: oldWeek,
			NewWeek: cloneCleaningWeek(*week),
			Date:    weekDate,
		})
	}

	if !result.UserRemoved && !foundInSchedule {
		return config, users, result, fmt.Errorf("Пользователь %d не найден ни в users.json, ни в расписании уборки.", userID)
	}

	sortCleaningSchedule(nextConfig.Cleaning.Schedule, loc)
	return nextConfig, nextUsers, result, nil
}

func replacementCandidates(candidateIDs []int64, weekUsers []int64) []int64 {
	result := make([]int64, 0, len(candidateIDs))
	for _, candidateID := range candidateIDs {
		if containsUserID(weekUsers, candidateID) {
			continue
		}
		result = append(result, candidateID)
	}
	return result
}

func containsUserID(userIDs []int64, targetID int64) bool {
	for _, userID := range userIDs {
		if userID == targetID {
			return true
		}
	}
	return false
}

func randomUserID(candidates []int64) (int64, error) {
	if len(candidates) == 0 {
		return 0, fmt.Errorf("нет доступных пользователей для случайного выбора")
	}

	value, err := rand.Int(rand.Reader, big.NewInt(int64(len(candidates))))
	if err != nil {
		return candidates[int(time.Now().UnixNano()%int64(len(candidates)))], nil
	}
	return candidates[value.Int64()], nil
}

func notifyCleaningUserRemoval(bot *tgbotapi.BotAPI, changes []CleaningWeekChange) {
	for _, change := range changes {
		if len(change.NewWeek.Users) != 2 {
			continue
		}
		for _, userID := range change.NewWeek.Users {
			text := strings.Join([]string{
				"Расписание уборки изменилось",
				fmt.Sprintf("Неделя: %s.", cleaningWeekRange(change.Date)),
				fmt.Sprintf("Новая пара: %s + %s.", formatUserForUserMessage(change.NewWeek.Users[0]), formatUserForUserMessage(change.NewWeek.Users[1])),
				"Проверьте актуальное расписание командой /calendar.",
			}, "\n")
			if _, err := bot.Send(menuMessage(userID, userID, text, getCurrentConfig())); err != nil {
				log.Printf("Не удалось отправить уведомление о замене удаленного пользователя %d: %v", userID, err)
				addAdminLog("WARN", "Не удалось отправить уведомление о remove_user пользователю %d", userID)
			}
		}
	}
}

type CleaningScheduleGenerationResult struct {
	Generated []CleaningWeek
	Removed   []CleaningWeek
	Replace   bool
	StartDate time.Time
	EndDate   time.Time
}

type userIDShuffler func([]int64) error

func generateCleaningScheduleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, args []string, config Config) {
	loc := cleaningLocation(config)
	startDate, weekCount, replace, err := parseGenerateScheduleArgs(args, loc)
	if err != nil {
		sendMenuMessage(bot, msg, err.Error(), config)
		return
	}

	confirmCommand := fmt.Sprintf("/admin generate_schedule %s %d", startDate.Format("2006-01-02"), weekCount)
	if replace {
		confirmCommand += " replace"
	}
	confirmCommand += " confirm"
	if !hasConfirm(args) {
		sendMenuMessage(bot, msg, adminConfirmText(confirmCommand), config)
		return
	}

	nextConfig, result, err := generateCleaningSchedule(config, usersSnapshot(), startDate, weekCount, replace, loc, shuffleUserIDs)
	if err != nil {
		sendMenuMessage(bot, msg, err.Error(), config)
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), config)
		addAdminLog("WARN", "Не удалось сохранить config.json после generate_schedule")
		return
	}

	setCurrentConfig(nextConfig)
	clearCleaningRuntimeStateForWeeks(generationAffectedWeekStarts(result))

	mode := "добавление"
	if result.Replace {
		mode = "замена"
	}
	addAdminLog("INFO", "Админ %d сгенерировал расписание уборки: %s, недель %d, удалено %d", msg.From.ID, mode, len(result.Generated), len(result.Removed))
	sendMenuMessage(bot, msg, cleaningScheduleGenerationSummary(result), nextConfig)
}

func parseGenerateScheduleArgs(args []string, loc *time.Location) (time.Time, int, bool, error) {
	if len(args) < 3 {
		return time.Time{}, 0, false, fmt.Errorf("Используйте: /admin generate_schedule YYYY-MM-DD WEEKS confirm")
	}

	startDate, err := time.ParseInLocation("2006-01-02", args[1], loc)
	if err != nil {
		return time.Time{}, 0, false, fmt.Errorf("Неверная дата начала %q. Используйте YYYY-MM-DD", args[1])
	}
	if startDate.Weekday() != time.Monday {
		return time.Time{}, 0, false, fmt.Errorf("Дата начала %s должна быть понедельником.", startDate.Format("2006-01-02"))
	}

	weekCount, err := strconv.Atoi(args[2])
	if err != nil || weekCount <= 0 {
		return time.Time{}, 0, false, fmt.Errorf("Количество недель должно быть положительным числом.")
	}
	if weekCount > 104 {
		return time.Time{}, 0, false, fmt.Errorf("За один раз можно сгенерировать не больше 104 недель.")
	}

	replace := false
	for _, arg := range args[3:] {
		switch arg {
		case "replace":
			replace = true
		case "confirm":
		default:
			return time.Time{}, 0, false, fmt.Errorf("Неизвестный аргумент %q. Используйте replace или confirm.", arg)
		}
	}
	return startDate, weekCount, replace, nil
}

func generateCleaningSchedule(config Config, users []User, startDate time.Time, weekCount int, replace bool, loc *time.Location, shuffle userIDShuffler) (Config, CleaningScheduleGenerationResult, error) {
	result := CleaningScheduleGenerationResult{
		Replace:   replace,
		StartDate: startDate,
		EndDate:   startDate.AddDate(0, 0, 7*(weekCount-1)),
	}
	if weekCount <= 0 {
		return config, result, fmt.Errorf("Количество недель должно быть положительным числом.")
	}
	if startDate.Weekday() != time.Monday {
		return config, result, fmt.Errorf("Дата начала %s должна быть понедельником.", startDate.Format("2006-01-02"))
	}
	if shuffle == nil {
		shuffle = shuffleUserIDs
	}

	userIDs := uniqueRegisteredUserIDs(users)
	if len(userIDs) < 2 {
		return config, result, fmt.Errorf("Для генерации расписания нужно минимум два зарегистрированных пользователя.")
	}
	if err := shuffle(userIDs); err != nil {
		return config, result, err
	}

	generatedDates := make(map[string]bool, weekCount)
	for i := 0; i < weekCount; i++ {
		generatedDates[startDate.AddDate(0, 0, 7*i).Format("2006-01-02")] = true
	}

	nextConfig := cloneConfig(config)
	preserved := make([]CleaningWeek, 0, len(nextConfig.Cleaning.Schedule))
	for _, week := range nextConfig.Cleaning.Schedule {
		weekDate, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err == nil && replace && !weekDate.Before(startDate) {
			result.Removed = append(result.Removed, cloneCleaningWeek(week))
			continue
		}
		if !replace && generatedDates[week.WeekStart] {
			return config, result, fmt.Errorf("Неделя %s уже есть в расписании. Используйте replace, если хотите пересобрать расписание с этой даты.", week.WeekStart)
		}
		preserved = append(preserved, week)
	}

	pairCounts := cleaningPairCounts(preserved)
	generated := buildGeneratedCleaningWeeks(userIDs, startDate, weekCount, pairCounts)
	nextConfig.Cleaning.Schedule = append(preserved, generated...)
	sortCleaningSchedule(nextConfig.Cleaning.Schedule, loc)
	result.Generated = generated
	return nextConfig, result, nil
}

func uniqueRegisteredUserIDs(users []User) []int64 {
	seen := make(map[int64]bool)
	userIDs := make([]int64, 0, len(users))
	for _, user := range users {
		if user.ID == 0 || seen[user.ID] {
			continue
		}
		seen[user.ID] = true
		userIDs = append(userIDs, user.ID)
	}
	sort.Slice(userIDs, func(i, j int) bool {
		return userIDs[i] < userIDs[j]
	})
	return userIDs
}

func shuffleUserIDs(userIDs []int64) error {
	for i := len(userIDs) - 1; i > 0; i-- {
		value, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return err
		}
		j := int(value.Int64())
		userIDs[i], userIDs[j] = userIDs[j], userIDs[i]
	}
	return nil
}

func buildGeneratedCleaningWeeks(userIDs []int64, startDate time.Time, weekCount int, pairCounts map[string]int) []CleaningWeek {
	order := make(map[int64]int, len(userIDs))
	for i, userID := range userIDs {
		order[userID] = i
	}

	assignmentCounts := make(map[int64]int, len(userIDs))
	generated := make([]CleaningWeek, 0, weekCount)
	for i := 0; i < weekCount; i++ {
		leftID, rightID := chooseGeneratedCleaningPair(userIDs, assignmentCounts, pairCounts, order)
		week := CleaningWeek{
			WeekStart: startDate.AddDate(0, 0, 7*i).Format("2006-01-02"),
			Users:     []int64{leftID, rightID},
		}
		generated = append(generated, week)
		assignmentCounts[leftID]++
		assignmentCounts[rightID]++
		pairCounts[cleaningPairKey(leftID, rightID)]++
	}
	return generated
}

func chooseGeneratedCleaningPair(userIDs []int64, assignmentCounts map[int64]int, pairCounts map[string]int, order map[int64]int) (int64, int64) {
	ordered := append([]int64(nil), userIDs...)
	sort.SliceStable(ordered, func(i, j int) bool {
		leftID := ordered[i]
		rightID := ordered[j]
		if assignmentCounts[leftID] != assignmentCounts[rightID] {
			return assignmentCounts[leftID] < assignmentCounts[rightID]
		}
		return order[leftID] < order[rightID]
	})

	leftID := ordered[0]
	rightID := ordered[1]
	for _, candidateID := range ordered[1:] {
		currentPairCount := pairCounts[cleaningPairKey(leftID, rightID)]
		candidatePairCount := pairCounts[cleaningPairKey(leftID, candidateID)]
		if candidatePairCount != currentPairCount {
			if candidatePairCount < currentPairCount {
				rightID = candidateID
			}
			continue
		}
		if assignmentCounts[candidateID] != assignmentCounts[rightID] {
			if assignmentCounts[candidateID] < assignmentCounts[rightID] {
				rightID = candidateID
			}
			continue
		}
		if order[candidateID] < order[rightID] {
			rightID = candidateID
		}
	}
	return leftID, rightID
}

func cleaningPairCounts(schedule []CleaningWeek) map[string]int {
	counts := make(map[string]int)
	for _, week := range schedule {
		if len(week.Users) != 2 {
			continue
		}
		counts[cleaningPairKey(week.Users[0], week.Users[1])]++
	}
	return counts
}

func cleaningPairKey(leftID, rightID int64) string {
	if leftID > rightID {
		leftID, rightID = rightID, leftID
	}
	return fmt.Sprintf("%d:%d", leftID, rightID)
}

func generationAffectedWeekStarts(result CleaningScheduleGenerationResult) []string {
	weekStarts := make([]string, 0, len(result.Removed)+len(result.Generated))
	for _, week := range result.Removed {
		weekStarts = append(weekStarts, week.WeekStart)
	}
	for _, week := range result.Generated {
		weekStarts = append(weekStarts, week.WeekStart)
	}
	return uniqueStrings(weekStarts)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool)
	unique := make([]string, 0, len(values))
	for _, value := range values {
		if seen[value] {
			continue
		}
		seen[value] = true
		unique = append(unique, value)
	}
	return unique
}

func cleaningScheduleGenerationSummary(result CleaningScheduleGenerationResult) string {
	mode := "добавлены новые недели"
	if result.Replace {
		mode = "расписание пересобрано с указанной даты"
	}

	lines := []string{
		"Готово. Расписание уборки сгенерировано.",
		fmt.Sprintf("Режим: %s.", mode),
		fmt.Sprintf("Период: %s-%s.", result.StartDate.Format("02.01.2006"), result.EndDate.AddDate(0, 0, 5).Format("02.01.2006")),
		fmt.Sprintf("Недель добавлено: %d.", len(result.Generated)),
	}
	if result.Replace {
		lines = append(lines, fmt.Sprintf("Старых недель удалено: %d.", len(result.Removed)))
	}
	lines = append(lines, "Проверьте результат через /admin export_schedule или /calendar.")
	return strings.Join(lines, "\n")
}

func clearCleaningRuntimeStateForWeeks(weekStarts []string) {
	if len(weekStarts) == 0 {
		return
	}

	stateMu.Lock()
	defer stateMu.Unlock()

	for _, weekStart := range weekStarts {
		delete(appState.CleaningPackageAssignments, weekStart)
		prefix := weekStart + ":"
		for key := range appState.SentCleaningReminders {
			if strings.HasPrefix(key, prefix) {
				delete(appState.SentCleaningReminders, key)
			}
		}
		for key := range appState.CleaningCompletionReports {
			if strings.HasPrefix(key, prefix) {
				delete(appState.CleaningCompletionReports, key)
			}
		}
	}
	saveAppStateLocked()
}

func resetCleaningScheduleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	nextConfig, removed := resetCleaningSchedule(config)
	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), config)
		addAdminLog("WARN", "Не удалось сохранить config.json после reset_schedule")
		return
	}

	setCurrentConfig(nextConfig)
	clearCleaningRuntimeState()
	addAdminLog("WARN", "Админ %d сбросил все недели уборки: удалено %d", msg.From.ID, removed)
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Все недели уборки сброшены. Удалено: %d.", removed), nextConfig)
}

func resetCleaningSchedule(config Config) (Config, int) {
	nextConfig := cloneConfig(config)
	removed := len(nextConfig.Cleaning.Schedule)
	nextConfig.Cleaning.Schedule = nil
	return nextConfig, removed
}

func clearCleaningRuntimeState() {
	stateMu.Lock()
	defer stateMu.Unlock()

	appState.SentCleaningReminders = make(map[string]bool)
	appState.CleaningPackageAssignments = make(map[string]CleaningPackageAssignment)
	appState.CleaningCompletionReports = make(map[string]CleaningCompletionReport)
	saveAppStateLocked()
}

func exportCleaningScheduleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	data, err := cleaningScheduleXLSX(config.Cleaning.Schedule)
	if err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось подготовить Excel: %v", err), config)
		addAdminLog("WARN", "Не удалось подготовить экспорт расписания уборки: %v", err)
		return
	}

	document := tgbotapi.NewDocument(msg.Chat.ID, tgbotapi.FileBytes{
		Name:  "cleaning_schedule.xlsx",
		Bytes: data,
	})
	document.Caption = "Расписание уборки. Отредактируйте файл и импортируйте обратно командой /admin import_schedule confirm."
	if _, err := bot.Send(document); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось отправить Excel: %v", err), config)
		addAdminLog("WARN", "Не удалось отправить экспорт расписания уборки админу %d", msg.From.ID)
		return
	}

	addAdminLog("INFO", "Админ %d экспортировал расписание уборки: недель %d", msg.From.ID, len(config.Cleaning.Schedule))
}

func importCleaningScheduleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	document, ok := scheduleImportDocument(msg)
	if !ok {
		sendMenuMessage(bot, msg, strings.Join([]string{
			"Прикрепите Excel-файл расписания.",
			"Вариант 1: отправьте .xlsx файлом с подписью /admin import_schedule confirm.",
			"Вариант 2: ответьте командой /admin import_schedule confirm на сообщение с Excel-файлом.",
		}, "\n"), config)
		return
	}

	if !isExcelDocument(document) {
		sendMenuMessage(bot, msg, "Нужен файл .xlsx с расписанием уборки.", config)
		return
	}

	data, err := downloadTelegramDocument(bot, document.FileID)
	if err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось скачать Excel: %v", err), config)
		addAdminLog("WARN", "Не удалось скачать Excel расписания уборки: %v", err)
		return
	}

	weeks, err := cleaningScheduleFromXLSX(data, cleaningLocation(config))
	if err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось импортировать расписание: %v", err), config)
		return
	}

	nextConfig := cloneConfig(config)
	nextConfig.Cleaning.Schedule = weeks
	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), config)
		addAdminLog("WARN", "Не удалось сохранить config.json после import_schedule")
		return
	}

	setCurrentConfig(nextConfig)
	clearCleaningRuntimeState()
	addAdminLog("INFO", "Админ %d импортировал расписание уборки из Excel: недель %d", msg.From.ID, len(weeks))
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Расписание импортировано из Excel. Недель: %d.", len(weeks)), nextConfig)
}

func scheduleImportDocument(msg *tgbotapi.Message) (*tgbotapi.Document, bool) {
	if msg.Document != nil {
		return msg.Document, true
	}
	if msg.ReplyToMessage != nil && msg.ReplyToMessage.Document != nil {
		return msg.ReplyToMessage.Document, true
	}
	return nil, false
}

func isExcelDocument(document *tgbotapi.Document) bool {
	filename := strings.ToLower(document.FileName)
	if strings.HasSuffix(filename, ".xlsx") {
		return true
	}
	return document.MimeType == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
}

func downloadTelegramDocument(bot *tgbotapi.BotAPI, fileID string) ([]byte, error) {
	file, err := bot.GetFile(tgbotapi.FileConfig{FileID: fileID})
	if err != nil {
		return nil, err
	}

	response, err := http.Get(file.Link(bot.Token))
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()

	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("Telegram вернул статус %s", response.Status)
	}
	return io.ReadAll(response.Body)
}

type CleaningScheduleExcelRow struct {
	WeekStart string
	UserIDA   int64
	UserIDB   int64
}

func cleaningScheduleXLSX(schedule []CleaningWeek) ([]byte, error) {
	rows := make([]CleaningScheduleExcelRow, 0, len(schedule))
	for _, week := range schedule {
		if len(week.Users) != 2 {
			continue
		}
		rows = append(rows, CleaningScheduleExcelRow{
			WeekStart: week.WeekStart,
			UserIDA:   week.Users[0],
			UserIDB:   week.Users[1],
		})
	}
	return buildCleaningScheduleXLSX(rows)
}

func buildCleaningScheduleXLSX(rows []CleaningScheduleExcelRow) ([]byte, error) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)

	files := map[string]string{
		"[Content_Types].xml":        xlsxContentTypesXML(),
		"_rels/.rels":                xlsxRootRelsXML(),
		"xl/workbook.xml":            xlsxWorkbookXML(),
		"xl/_rels/workbook.xml.rels": xlsxWorkbookRelsXML(),
		"xl/styles.xml":              xlsxStylesXML(),
		"xl/worksheets/sheet1.xml":   xlsxScheduleSheetXML(rows),
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		fileWriter, err := writer.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := fileWriter.Write([]byte(files[name])); err != nil {
			return nil, err
		}
	}

	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func xlsxContentTypesXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>
</Types>`
}

func xlsxRootRelsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
}

func xlsxWorkbookXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="schedule" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
}

func xlsxWorkbookRelsXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>
</Relationships>`
}

func xlsxStylesXML() string {
	return `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <fonts count="2"><font><sz val="11"/><name val="Calibri"/></font><font><b/><sz val="11"/><name val="Calibri"/></font></fonts>
  <fills count="1"><fill><patternFill patternType="none"/></fill></fills>
  <borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
  <cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
  <cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/></cellXfs>
  <cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`
}

func xlsxScheduleSheetXML(rows []CleaningScheduleExcelRow) string {
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	sb.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sb.WriteString(`<cols><col min="1" max="1" width="16" customWidth="1"/><col min="2" max="3" width="18" customWidth="1"/></cols>`)
	sb.WriteString(`<sheetData>`)
	sb.WriteString(`<row r="1">`)
	sb.WriteString(xlsxInlineCell("A1", "week_start", 1))
	sb.WriteString(xlsxInlineCell("B1", "user_id_a", 1))
	sb.WriteString(xlsxInlineCell("C1", "user_id_b", 1))
	sb.WriteString(`</row>`)

	for i, row := range rows {
		excelRow := i + 2
		sb.WriteString(fmt.Sprintf(`<row r="%d">`, excelRow))
		sb.WriteString(xlsxInlineCell(fmt.Sprintf("A%d", excelRow), row.WeekStart, 0))
		sb.WriteString(xlsxNumberCell(fmt.Sprintf("B%d", excelRow), row.UserIDA))
		sb.WriteString(xlsxNumberCell(fmt.Sprintf("C%d", excelRow), row.UserIDB))
		sb.WriteString(`</row>`)
	}

	sb.WriteString(`</sheetData>`)
	sb.WriteString(`<autoFilter ref="A1:C1"/>`)
	sb.WriteString(`</worksheet>`)
	return sb.String()
}

func xlsxInlineCell(ref, value string, style int) string {
	styleAttr := ""
	if style > 0 {
		styleAttr = fmt.Sprintf(` s="%d"`, style)
	}
	return fmt.Sprintf(`<c r="%s" t="inlineStr"%s><is><t>%s</t></is></c>`, ref, styleAttr, xmlEscape(value))
}

func xlsxNumberCell(ref string, value int64) string {
	return fmt.Sprintf(`<c r="%s"><v>%d</v></c>`, ref, value)
}

func xmlEscape(value string) string {
	var buffer bytes.Buffer
	if err := xml.EscapeText(&buffer, []byte(value)); err != nil {
		return value
	}
	return buffer.String()
}

func cleaningScheduleFromXLSX(data []byte, loc *time.Location) ([]CleaningWeek, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("файл не похож на .xlsx")
	}

	sharedStrings, err := readXLSXSharedStrings(reader)
	if err != nil {
		return nil, err
	}

	worksheetData, err := readFirstXLSXWorksheet(reader)
	if err != nil {
		return nil, err
	}

	matrix, err := parseXLSXWorksheet(worksheetData, sharedStrings)
	if err != nil {
		return nil, err
	}
	return cleaningScheduleFromMatrix(matrix, loc)
}

func readXLSXSharedStrings(reader *zip.Reader) ([]string, error) {
	data, ok, err := readXLSXFile(reader, "xl/sharedStrings.xml")
	if err != nil || !ok {
		return nil, err
	}

	var parsed xlsxSharedStrings
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return nil, fmt.Errorf("не удалось прочитать sharedStrings.xml: %w", err)
	}

	result := make([]string, 0, len(parsed.Items))
	for _, item := range parsed.Items {
		result = append(result, item.Text())
	}
	return result, nil
}

func readFirstXLSXWorksheet(reader *zip.Reader) ([]byte, error) {
	for _, file := range reader.File {
		if strings.HasPrefix(file.Name, "xl/worksheets/sheet") && strings.HasSuffix(file.Name, ".xml") {
			data, ok, err := readXLSXFile(reader, file.Name)
			if err != nil {
				return nil, err
			}
			if ok {
				return data, nil
			}
		}
	}
	return nil, fmt.Errorf("в Excel не найден лист с расписанием")
}

func readXLSXFile(reader *zip.Reader, name string) ([]byte, bool, error) {
	for _, file := range reader.File {
		if file.Name != name {
			continue
		}

		rc, err := file.Open()
		if err != nil {
			return nil, false, err
		}
		defer rc.Close()

		data, err := io.ReadAll(rc)
		return data, true, err
	}
	return nil, false, nil
}

type xlsxSharedStrings struct {
	Items []xlsxSharedStringItem `xml:"si"`
}

type xlsxSharedStringItem struct {
	PlainText string            `xml:"t"`
	Runs      []xlsxRichTextRun `xml:"r"`
}

type xlsxRichTextRun struct {
	Text string `xml:"t"`
}

func (item xlsxSharedStringItem) Text() string {
	if item.PlainText != "" {
		return item.PlainText
	}

	var sb strings.Builder
	for _, run := range item.Runs {
		sb.WriteString(run.Text)
	}
	return sb.String()
}

type xlsxWorksheet struct {
	Rows []xlsxRow `xml:"sheetData>row"`
}

type xlsxRow struct {
	Cells []xlsxCell `xml:"c"`
}

type xlsxCell struct {
	Ref          string           `xml:"r,attr"`
	Type         string           `xml:"t,attr"`
	Value        string           `xml:"v"`
	InlineString xlsxInlineString `xml:"is"`
}

type xlsxInlineString struct {
	PlainText string            `xml:"t"`
	Runs      []xlsxRichTextRun `xml:"r"`
}

func (inline xlsxInlineString) Text() string {
	if inline.PlainText != "" {
		return inline.PlainText
	}

	var sb strings.Builder
	for _, run := range inline.Runs {
		sb.WriteString(run.Text)
	}
	return sb.String()
}

func parseXLSXWorksheet(data []byte, sharedStrings []string) ([][]string, error) {
	var worksheet xlsxWorksheet
	if err := xml.Unmarshal(data, &worksheet); err != nil {
		return nil, fmt.Errorf("не удалось прочитать лист Excel: %w", err)
	}

	matrix := make([][]string, 0, len(worksheet.Rows))
	for _, row := range worksheet.Rows {
		values := make(map[int]string)
		maxCol := -1
		for _, cell := range row.Cells {
			col := xlsxColumnIndex(cell.Ref)
			if col < 0 {
				continue
			}
			values[col] = xlsxCellText(cell, sharedStrings)
			if col > maxCol {
				maxCol = col
			}
		}

		if maxCol < 0 {
			matrix = append(matrix, nil)
			continue
		}

		rowValues := make([]string, maxCol+1)
		for col, value := range values {
			rowValues[col] = value
		}
		matrix = append(matrix, rowValues)
	}
	return matrix, nil
}

func xlsxCellText(cell xlsxCell, sharedStrings []string) string {
	switch cell.Type {
	case "s":
		index, err := strconv.Atoi(strings.TrimSpace(cell.Value))
		if err == nil && index >= 0 && index < len(sharedStrings) {
			return sharedStrings[index]
		}
		return ""
	case "inlineStr":
		return cell.InlineString.Text()
	default:
		return cell.Value
	}
}

func xlsxColumnIndex(ref string) int {
	if ref == "" {
		return -1
	}

	result := 0
	seenLetter := false
	for _, char := range ref {
		if char >= 'A' && char <= 'Z' {
			result = result*26 + int(char-'A'+1)
			seenLetter = true
			continue
		}
		if char >= 'a' && char <= 'z' {
			result = result*26 + int(char-'a'+1)
			seenLetter = true
			continue
		}
		break
	}
	if !seenLetter {
		return -1
	}
	return result - 1
}

func cleaningScheduleFromMatrix(matrix [][]string, loc *time.Location) ([]CleaningWeek, error) {
	if len(matrix) == 0 {
		return nil, fmt.Errorf("таблица пустая")
	}

	headers := xlsxHeaderIndexes(matrix[0])
	weekCol, okWeek := headers["week_start"]
	leftCol, okLeft := headers["user_id_a"]
	rightCol, okRight := headers["user_id_b"]
	if !okWeek || !okLeft || !okRight {
		return nil, fmt.Errorf("нужны колонки: week_start, user_id_a, user_id_b")
	}

	weeks := make([]CleaningWeek, 0, len(matrix)-1)
	seenWeeks := make(map[string]bool)
	for i, row := range matrix[1:] {
		if xlsxRowEmpty(row) {
			continue
		}

		rowNumber := i + 2
		weekStart, err := parseCleaningScheduleWeekStart(xlsxValue(row, weekCol), loc)
		if err != nil {
			return nil, fmt.Errorf("строка %d: %w", rowNumber, err)
		}
		if weekStart.Weekday() != time.Monday {
			return nil, fmt.Errorf("строка %d: дата %s должна быть понедельником", rowNumber, weekStart.Format("2006-01-02"))
		}

		weekKey := weekStart.Format("2006-01-02")
		if seenWeeks[weekKey] {
			return nil, fmt.Errorf("строка %d: неделя %s дублируется", rowNumber, weekKey)
		}
		seenWeeks[weekKey] = true

		leftID, err := parseCleaningScheduleUserID(xlsxValue(row, leftCol))
		if err != nil {
			return nil, fmt.Errorf("строка %d, user_id_a: %w", rowNumber, err)
		}
		rightID, err := parseCleaningScheduleUserID(xlsxValue(row, rightCol))
		if err != nil {
			return nil, fmt.Errorf("строка %d, user_id_b: %w", rowNumber, err)
		}
		if leftID == rightID {
			return nil, fmt.Errorf("строка %d: в паре должны быть два разных пользователя", rowNumber)
		}

		weeks = append(weeks, CleaningWeek{
			WeekStart: weekKey,
			Users:     []int64{leftID, rightID},
		})
	}

	sortCleaningSchedule(weeks, loc)
	return weeks, nil
}

func xlsxHeaderIndexes(row []string) map[string]int {
	headers := make(map[string]int)
	for i, value := range row {
		key := strings.ToLower(strings.TrimSpace(value))
		if key != "" {
			headers[key] = i
		}
	}
	return headers
}

func xlsxRowEmpty(row []string) bool {
	for _, value := range row {
		if strings.TrimSpace(value) != "" {
			return false
		}
	}
	return true
}

func xlsxValue(row []string, index int) string {
	if index < 0 || index >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[index])
}

func parseCleaningScheduleWeekStart(value string, loc *time.Location) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, fmt.Errorf("дата недели пустая")
	}

	if parsed, err := time.ParseInLocation("2006-01-02", value, loc); err == nil {
		return parsed, nil
	}
	if parsed, err := time.ParseInLocation("02.01.2006", value, loc); err == nil {
		return parsed, nil
	}
	if parsed, err := time.ParseInLocation(time.RFC3339, value, loc); err == nil {
		return parsed, nil
	}
	if serial, err := strconv.ParseFloat(value, 64); err == nil {
		days := int(serial)
		if days > 0 {
			return time.Date(1899, 12, 30, 0, 0, 0, 0, loc).AddDate(0, 0, days), nil
		}
	}

	return time.Time{}, fmt.Errorf("дата %q должна быть в формате YYYY-MM-DD", value)
}

func parseCleaningScheduleUserID(value string) (int64, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, fmt.Errorf("Telegram ID пустой")
	}

	id, err := strconv.ParseInt(value, 10, 64)
	if err == nil {
		return id, nil
	}

	if number, err := strconv.ParseFloat(value, 64); err == nil {
		id := int64(number)
		if number != float64(id) {
			return 0, fmt.Errorf("Telegram ID должен быть целым числом")
		}
		return id, nil
	}

	return 0, fmt.Errorf("Telegram ID должен быть числом")
}

func adminLogsText(limit int) string {
	entries := adminLogEntries(limit)
	if len(entries) == 0 {
		return "Логи пока пустые."
	}

	var sb strings.Builder
	sb.WriteString("Логи бота\n")
	for _, entry := range entries {
		sb.WriteString(fmt.Sprintf("• %s [%s] %s\n", entry.Time, entry.Level, entry.Message))
	}
	return strings.TrimRight(sb.String(), "\n")
}

func cleaningDebugText(config Config, now time.Time, loc *time.Location) string {
	assignments := validCleaningAssignments(config, loc)
	events := upcomingCleaningReminderEvents(config, now, loc, 10)

	var sb strings.Builder
	sb.WriteString("Отладка уборки\n")
	sb.WriteString(fmt.Sprintf("Напоминания: %s\n", boolStatus(config.Features.CleaningRemindersEnabled)))
	sb.WriteString(fmt.Sprintf("Timezone: %s\n", loc.String()))
	sb.WriteString(fmt.Sprintf("Сейчас: %s\n", now.Format("2006-01-02 15:04")))
	sb.WriteString(fmt.Sprintf("Недель в расписании: %d\n", len(config.Cleaning.Schedule)))
	sb.WriteString(fmt.Sprintf("Валидных недель: %d\n", len(assignments)))

	if len(events) == 0 {
		sb.WriteString("\nБлижайших напоминаний нет.")
	} else {
		sb.WriteString("\nБлижайшие напоминания:\n")
		sb.WriteString(formatCleaningReminderEventsGrouped(events))
	}

	sb.WriteString("\nПредпросмотр текста:\n")
	sb.WriteString("/debug_cleaning preview YYYY-MM-DD week_start\n")
	sb.WriteString("\nТестовая отправка себе:\n")
	sb.WriteString("/debug_cleaning send YYYY-MM-DD week_start\n")
	sb.WriteString("\nОперации с расписанием:\n")
	sb.WriteString("/debug_cleaning shift YYYY-MM-DD\n")
	sb.WriteString("/debug_cleaning swap YYYY-MM-DD USER_ID_A USER_ID_B\n")
	sb.WriteString("\nКлючи: week_before, three_days_before, day_before, week_start")

	return strings.TrimRight(sb.String(), "\n")
}

func cleaningDebugUsage() string {
	return strings.Join([]string{
		"Использование:",
		"/debug_cleaning — ближайшие напоминания",
		"/debug_cleaning preview YYYY-MM-DD week_start — предпросмотр текста",
		"/debug_cleaning send YYYY-MM-DD week_start — отправить тестовое сообщение себе",
		"/debug_cleaning shift YYYY-MM-DD — сдвинуть выбранную и следующие недели на неделю вперед",
		"/debug_cleaning swap YYYY-MM-DD USER_ID_A USER_ID_B — USER_ID_A из выбранной недели меняется с ближайшей неделей USER_ID_B",
		"Ключи: week_before, three_days_before, day_before, week_start",
	}, "\n")
}

func sendCleaningReminderTest(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config, weekStart, reminderKey string, loc *time.Location) {
	job, errText := cleaningReminderTestJob(config, weekStart, reminderKey, msg.From.ID, loc)
	if errText != "" {
		sendMenuMessage(bot, msg, errText, config)
		return
	}
	job = withPreviewCleaningPackage(job)

	if _, err := bot.Send(menuMessage(msg.Chat.ID, msg.From.ID, cleaningReminderText(job), config)); err != nil {
		log.Printf("Не удалось отправить тестовое напоминание об уборке пользователю %d: %v", msg.Chat.ID, err)
		addAdminLog("WARN", "Не удалось отправить тестовое напоминание %s за неделю %s админу %d", reminderKey, weekStart, msg.From.ID)
		return
	}

	addAdminLog("INFO", "Тестовое напоминание отправлено админу %d: %s, неделя %s", msg.From.ID, reminderKey, weekStart)
	sendCleaningPackagePDF(bot, msg.Chat.ID, job, config)
}

func cleaningReminderTestJob(config Config, weekStart, reminderKey string, requesterID int64, loc *time.Location) (CleaningReminderJob, string) {
	assignment, ok := findCleaningAssignment(config, weekStart, loc)
	if !ok {
		return CleaningReminderJob{}, fmt.Sprintf("Неделя уборки %s не найдена в расписании.", weekStart)
	}

	reminder, ok := findCleaningReminder(reminderKey)
	if !ok {
		return CleaningReminderJob{}, cleaningDebugUsage()
	}

	userID := assignment.Week.Users[0]
	partnerID := assignment.Week.Users[1]
	if requesterPartnerID, ok := cleaningPartnerID(assignment.Week, requesterID); ok {
		userID = requesterID
		partnerID = requesterPartnerID
	}

	return CleaningReminderJob{
		Reminder:      reminder,
		Week:          assignment.Week,
		WeekStartDate: assignment.WeekStartDate,
		UserID:        userID,
		PartnerID:     partnerID,
	}, ""
}

type CleaningWeekShift struct {
	OldWeek CleaningWeek
	NewWeek CleaningWeek
	OldDate time.Time
	NewDate time.Time
}

type CleaningWeekChange struct {
	OldWeek CleaningWeek
	NewWeek CleaningWeek
	Date    time.Time
}

func shiftCleaningScheduleCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, weekStart string, loc *time.Location) {
	nextConfig, shifts, err := shiftCleaningSchedule(getCurrentConfig(), weekStart, loc)
	if err != nil {
		sendMenuMessage(bot, msg, err.Error(), getCurrentConfig())
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), getCurrentConfig())
		addAdminLog("WARN", "Не удалось сохранить config.json после shift %s", weekStart)
		return
	}
	setCurrentConfig(nextConfig)
	notifyCleaningScheduleShift(bot, shifts)

	addAdminLog("INFO", "Расписание уборки сдвинуто с недели %s: недель изменено %d, админ %d", weekStart, len(shifts), msg.From.ID)
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Сдвинуто недель: %d. Участникам отправлены уведомления.", len(shifts)), nextConfig)
}

func shiftCleaningSchedule(config Config, weekStart string, loc *time.Location) (Config, []CleaningWeekShift, error) {
	targetDate, err := time.ParseInLocation("2006-01-02", weekStart, loc)
	if err != nil {
		return config, nil, fmt.Errorf("Неверная дата недели %q. Используйте YYYY-MM-DD", weekStart)
	}

	found := false
	shifts := make([]CleaningWeekShift, 0)
	nextConfig := cloneConfig(config)
	for i, week := range nextConfig.Cleaning.Schedule {
		weekDate, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err != nil {
			continue
		}
		if weekDate.Before(targetDate) {
			continue
		}

		if week.WeekStart == weekStart {
			found = true
		}

		oldWeek := CleaningWeek{
			WeekStart: week.WeekStart,
			Users:     append([]int64(nil), week.Users...),
		}
		newDate := weekDate.AddDate(0, 0, 7)
		nextConfig.Cleaning.Schedule[i].WeekStart = newDate.Format("2006-01-02")
		newWeek := CleaningWeek{
			WeekStart: nextConfig.Cleaning.Schedule[i].WeekStart,
			Users:     append([]int64(nil), nextConfig.Cleaning.Schedule[i].Users...),
		}
		shifts = append(shifts, CleaningWeekShift{
			OldWeek: oldWeek,
			NewWeek: newWeek,
			OldDate: weekDate,
			NewDate: newDate,
		})
	}

	if !found {
		return config, nil, fmt.Errorf("Неделя уборки %s не найдена в расписании.", weekStart)
	}

	sortCleaningSchedule(nextConfig.Cleaning.Schedule, loc)
	return nextConfig, shifts, nil
}

func notifyCleaningScheduleShift(bot *tgbotapi.BotAPI, shifts []CleaningWeekShift) {
	for _, shift := range shifts {
		if len(shift.NewWeek.Users) != 2 {
			continue
		}
		recipients := uniqueUserIDs(append(append([]int64(nil), shift.OldWeek.Users...), shift.NewWeek.Users...))
		for _, userID := range recipients {
			text := strings.Join([]string{
				"Расписание уборки изменилось",
				fmt.Sprintf("Неделя %s перенесена на %s.", cleaningWeekRange(shift.OldDate), cleaningWeekRange(shift.NewDate)),
				fmt.Sprintf("Пара: %s + %s.", formatUserForUserMessage(shift.NewWeek.Users[0]), formatUserForUserMessage(shift.NewWeek.Users[1])),
				"Проверьте актуальное расписание командой /calendar.",
			}, "\n")
			if _, err := bot.Send(menuMessage(userID, userID, text, getCurrentConfig())); err != nil {
				log.Printf("Не удалось отправить уведомление о сдвиге расписания пользователю %d: %v", userID, err)
				addAdminLog("WARN", "Не удалось отправить уведомление о сдвиге расписания пользователю %d", userID)
			}
		}
	}
}

func swapCleaningUsersCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, weekStart, leftRaw, rightRaw string, loc *time.Location) {
	leftID, err := strconv.ParseInt(leftRaw, 10, 64)
	if err != nil {
		sendMenuMessage(bot, msg, "Неверный USER_ID_A. Используйте числовой Telegram ID.", getCurrentConfig())
		return
	}
	rightID, err := strconv.ParseInt(rightRaw, 10, 64)
	if err != nil {
		sendMenuMessage(bot, msg, "Неверный USER_ID_B. Используйте числовой Telegram ID.", getCurrentConfig())
		return
	}

	nextConfig, changes, err := swapCleaningUsers(getCurrentConfig(), weekStart, leftID, rightID, loc)
	if err != nil {
		sendMenuMessage(bot, msg, err.Error(), getCurrentConfig())
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		sendMenuMessage(bot, msg, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err), getCurrentConfig())
		addAdminLog("WARN", "Не удалось сохранить config.json после swap %d %d", leftID, rightID)
		return
	}
	setCurrentConfig(nextConfig)
	notifyCleaningScheduleSwap(bot, changes)

	addAdminLog("INFO", "Пользователи обменены через неделю %s: %d <-> %d, админ %d", weekStart, leftID, rightID, msg.From.ID)
	sendMenuMessage(bot, msg, fmt.Sprintf("Готово. Изменено недель: %d. Участникам отправлены уведомления.", len(changes)), nextConfig)
}

func swapCleaningUsers(config Config, weekStart string, leftID, rightID int64, loc *time.Location) (Config, []CleaningWeekChange, error) {
	if leftID == rightID {
		return config, nil, fmt.Errorf("Нельзя поменять пользователя самого с собой.")
	}

	weekDate, err := time.ParseInLocation("2006-01-02", weekStart, loc)
	if err != nil {
		return config, nil, fmt.Errorf("Неверная дата недели %q. Используйте YYYY-MM-DD", weekStart)
	}

	nextConfig := cloneConfig(config)
	targetIndex := -1
	swapIndex := -1
	var swapDate time.Time
	for i, week := range nextConfig.Cleaning.Schedule {
		currentDate, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err != nil {
			continue
		}

		if week.WeekStart != weekStart {
			if len(week.Users) == 2 && !currentDate.Before(weekDate) && cleaningWeekHasUser(week, rightID) {
				if swapIndex == -1 || currentDate.Before(swapDate) {
					swapIndex = i
					swapDate = currentDate
				}
			}
			continue
		}

		targetIndex = i
		if len(week.Users) != 2 {
			return config, nil, fmt.Errorf("Неделя уборки %s должна содержать двух пользователей.", weekStart)
		}
		if !cleaningWeekHasUser(week, leftID) {
			return config, nil, fmt.Errorf("В выбранной неделе %s нет пользователя %d.", weekStart, leftID)
		}
		if cleaningWeekHasUser(week, rightID) {
			swapIndex = i
			swapDate = currentDate
		}
	}

	if targetIndex == -1 {
		return config, nil, fmt.Errorf("Неделя уборки %s не найдена в расписании.", weekStart)
	}

	if swapIndex == -1 {
		return config, nil, fmt.Errorf("У пользователя %d нет ближайшей будущей недели уборки начиная с %s.", rightID, weekStart)
	}

	changes := make([]CleaningWeekChange, 0, 2)
	if targetIndex == swapIndex {
		oldWeek := cloneCleaningWeek(nextConfig.Cleaning.Schedule[targetIndex])
		nextWeek := cloneCleaningWeek(oldWeek)
		for i, userID := range oldWeek.Users {
			switch userID {
			case leftID:
				nextWeek.Users[i] = rightID
			case rightID:
				nextWeek.Users[i] = leftID
			}
		}
		nextConfig.Cleaning.Schedule[targetIndex] = nextWeek
		changes = append(changes, CleaningWeekChange{
			OldWeek: oldWeek,
			NewWeek: cloneCleaningWeek(nextWeek),
			Date:    weekDate,
		})
		sortCleaningSchedule(nextConfig.Cleaning.Schedule, loc)
		return nextConfig, changes, nil
	}

	if cleaningWeekHasUser(nextConfig.Cleaning.Schedule[swapIndex], leftID) {
		return config, nil, fmt.Errorf("Ближайшая неделя пользователя %d уже содержит пользователя %d.", rightID, leftID)
	}

	oldTargetWeek := cloneCleaningWeek(nextConfig.Cleaning.Schedule[targetIndex])
	replaceCleaningUser(&nextConfig.Cleaning.Schedule[targetIndex], leftID, rightID)
	changes = append(changes, CleaningWeekChange{
		OldWeek: oldTargetWeek,
		NewWeek: cloneCleaningWeek(nextConfig.Cleaning.Schedule[targetIndex]),
		Date:    weekDate,
	})

	oldSwapWeek := cloneCleaningWeek(nextConfig.Cleaning.Schedule[swapIndex])
	replaceCleaningUser(&nextConfig.Cleaning.Schedule[swapIndex], rightID, leftID)
	changes = append(changes, CleaningWeekChange{
		OldWeek: oldSwapWeek,
		NewWeek: cloneCleaningWeek(nextConfig.Cleaning.Schedule[swapIndex]),
		Date:    swapDate,
	})

	sortCleaningSchedule(nextConfig.Cleaning.Schedule, loc)
	return nextConfig, changes, nil
}

func cloneCleaningWeek(week CleaningWeek) CleaningWeek {
	return CleaningWeek{
		WeekStart: week.WeekStart,
		Users:     append([]int64(nil), week.Users...),
	}
}

func replaceCleaningUser(week *CleaningWeek, fromID, toID int64) {
	for i, userID := range week.Users {
		if userID == fromID {
			week.Users[i] = toID
		}
	}
}

func notifyCleaningScheduleSwap(bot *tgbotapi.BotAPI, changes []CleaningWeekChange) {
	for _, change := range changes {
		if len(change.NewWeek.Users) != 2 {
			continue
		}
		recipients := uniqueUserIDs(append(append([]int64(nil), change.OldWeek.Users...), change.NewWeek.Users...))
		for _, userID := range recipients {
			text := strings.Join([]string{
				"Расписание уборки изменилось",
				fmt.Sprintf("Неделя: %s.", cleaningWeekRange(change.Date)),
				fmt.Sprintf("Новая пара: %s + %s.", formatUserForUserMessage(change.NewWeek.Users[0]), formatUserForUserMessage(change.NewWeek.Users[1])),
				"Проверьте актуальное расписание командой /calendar.",
			}, "\n")
			if _, err := bot.Send(menuMessage(userID, userID, text, getCurrentConfig())); err != nil {
				log.Printf("Не удалось отправить уведомление о замене в расписании пользователю %d: %v", userID, err)
				addAdminLog("WARN", "Не удалось отправить уведомление о swap пользователю %d", userID)
			}
		}
	}
}

func cleaningReminderPreviewText(config Config, weekStart, reminderKey string, loc *time.Location) string {
	assignment, ok := findCleaningAssignment(config, weekStart, loc)
	if !ok {
		return fmt.Sprintf("Неделя уборки %s не найдена в расписании.", weekStart)
	}

	reminder, ok := findCleaningReminder(reminderKey)
	if !ok {
		return cleaningDebugUsage()
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("Предпросмотр %s для недели %s\n", reminderKey, cleaningWeekRange(assignment.WeekStartDate)))
	for i, userID := range assignment.Week.Users {
		partnerID := assignment.Week.Users[0]
		if i == 0 {
			partnerID = assignment.Week.Users[1]
		}

		job := CleaningReminderJob{
			Reminder:      reminder,
			Week:          assignment.Week,
			WeekStartDate: assignment.WeekStartDate,
			UserID:        userID,
			PartnerID:     partnerID,
		}
		job = withPreviewCleaningPackage(job)

		sb.WriteString("\nДля ")
		sb.WriteString(formatUserByID(userID))
		sb.WriteString(":\n")
		sb.WriteString(cleaningReminderText(job))
		if path, caption, ok := cleaningPackagePDFPath(job, config); ok {
			sb.WriteString("\n\n")
			sb.WriteString(caption)
			sb.WriteString(" будет отправлен отдельным файлом: ")
			sb.WriteString(path)
		} else if path, ok := cleaningRegulationPDFPath(job, config); ok {
			sb.WriteString("\n\nPDF регламента будет отправлен отдельным файлом: ")
			sb.WriteString(path)
		}
		sb.WriteString("\n")
	}

	return strings.TrimRight(sb.String(), "\n")
}

type CleaningAssignment struct {
	Week          CleaningWeek
	WeekStartDate time.Time
}

type CleaningReminderEvent struct {
	Reminder      CleaningReminder
	Week          CleaningWeek
	WeekStartDate time.Time
	At            time.Time
}

func cleaningLocation(config Config) *time.Location {
	timezone := config.Cleaning.Timezone
	if timezone == "" {
		timezone = "Europe/Moscow"
	}

	loc, err := time.LoadLocation(timezone)
	if err != nil {
		log.Printf("Не удалось загрузить timezone %q, используется локальное время: %v", timezone, err)
		return time.Local
	}
	return loc
}

func validCleaningAssignments(config Config, loc *time.Location) []CleaningAssignment {
	assignments := make([]CleaningAssignment, 0)
	for _, week := range config.Cleaning.Schedule {
		if len(week.Users) != 2 {
			continue
		}

		weekStart, err := time.ParseInLocation("2006-01-02", week.WeekStart, loc)
		if err != nil {
			continue
		}

		assignments = append(assignments, CleaningAssignment{
			Week:          week,
			WeekStartDate: weekStart,
		})
	}

	sort.Slice(assignments, func(i, j int) bool {
		return assignments[i].WeekStartDate.Before(assignments[j].WeekStartDate)
	})
	return assignments
}

func upcomingCleaningAssignments(config Config, now time.Time, loc *time.Location) []CleaningAssignment {
	today := dateOnly(now, loc)
	assignments := validCleaningAssignments(config, loc)
	upcoming := make([]CleaningAssignment, 0, len(assignments))
	for _, assignment := range assignments {
		weekEnd := assignment.WeekStartDate.AddDate(0, 0, 5)
		if today.After(weekEnd) {
			continue
		}
		upcoming = append(upcoming, assignment)
	}
	return upcoming
}

func activeCleaningAssignmentForUser(config Config, userID int64, now time.Time, loc *time.Location) (CleaningAssignment, bool) {
	today := dateOnly(now, loc)
	for _, assignment := range validCleaningAssignments(config, loc) {
		if !cleaningWeekHasUser(assignment.Week, userID) {
			continue
		}

		weekEnd := assignment.WeekStartDate.AddDate(0, 0, 5)
		if today.Before(assignment.WeekStartDate) || today.After(weekEnd) {
			continue
		}
		return assignment, true
	}
	return CleaningAssignment{}, false
}

func personalCleaningAssignments(assignments []CleaningAssignment, userID int64) []CleaningAssignment {
	personal := make([]CleaningAssignment, 0)
	for _, assignment := range assignments {
		if cleaningWeekHasUser(assignment.Week, userID) {
			personal = append(personal, assignment)
		}
	}
	return personal
}

func sortCleaningSchedule(schedule []CleaningWeek, loc *time.Location) {
	sort.SliceStable(schedule, func(i, j int) bool {
		left, leftErr := time.ParseInLocation("2006-01-02", schedule[i].WeekStart, loc)
		right, rightErr := time.ParseInLocation("2006-01-02", schedule[j].WeekStart, loc)
		if leftErr != nil || rightErr != nil {
			return schedule[i].WeekStart < schedule[j].WeekStart
		}
		return left.Before(right)
	})
}

func uniqueUserIDs(userIDs []int64) []int64 {
	seen := make(map[int64]bool)
	unique := make([]int64, 0, len(userIDs))
	for _, userID := range userIDs {
		if seen[userID] {
			continue
		}
		seen[userID] = true
		unique = append(unique, userID)
	}
	return unique
}

func upcomingCleaningReminderEvents(config Config, now time.Time, loc *time.Location, limit int) []CleaningReminderEvent {
	events := make([]CleaningReminderEvent, 0)
	now = now.Truncate(time.Minute)
	for _, assignment := range validCleaningAssignments(config, loc) {
		for _, reminder := range cleaningReminders {
			reminderAt := cleaningReminderTime(assignment.WeekStartDate, reminder)
			if reminderAt.Before(now) {
				continue
			}
			events = append(events, CleaningReminderEvent{
				Reminder:      reminder,
				Week:          assignment.Week,
				WeekStartDate: assignment.WeekStartDate,
				At:            reminderAt,
			})
		}
	}

	sort.Slice(events, func(i, j int) bool {
		return events[i].At.Before(events[j].At)
	})

	if limit > 0 && len(events) > limit {
		return events[:limit]
	}
	return events
}

func findCleaningAssignment(config Config, weekStart string, loc *time.Location) (CleaningAssignment, bool) {
	for _, assignment := range validCleaningAssignments(config, loc) {
		if assignment.Week.WeekStart == weekStart {
			return assignment, true
		}
	}
	return CleaningAssignment{}, false
}

func findCleaningReminder(key string) (CleaningReminder, bool) {
	for _, reminder := range cleaningReminders {
		if reminder.Key == key {
			return reminder, true
		}
	}
	return CleaningReminder{}, false
}

func dateOnly(t time.Time, loc *time.Location) time.Time {
	year, month, day := t.In(loc).Date()
	return time.Date(year, month, day, 0, 0, 0, 0, loc)
}

func cleaningReminderTime(weekStart time.Time, reminder CleaningReminder) time.Time {
	return weekStart.AddDate(0, 0, reminder.OffsetDays).
		Add(time.Duration(reminder.Hour)*time.Hour + time.Duration(reminder.Minute)*time.Minute)
}

func cleaningWeekHasUser(week CleaningWeek, userID int64) bool {
	for _, weekUserID := range week.Users {
		if weekUserID == userID {
			return true
		}
	}
	return false
}

func cleaningPartnerID(week CleaningWeek, userID int64) (int64, bool) {
	if len(week.Users) != 2 {
		return 0, false
	}
	if week.Users[0] == userID {
		return week.Users[1], true
	}
	if week.Users[1] == userID {
		return week.Users[0], true
	}
	return 0, false
}

func formatCleaningAssignment(assignment CleaningAssignment) string {
	return fmt.Sprintf(
		"%s — %s + %s",
		cleaningWeekRange(assignment.WeekStartDate),
		formatUserByID(assignment.Week.Users[0]),
		formatUserByID(assignment.Week.Users[1]),
	)
}

func formatPersonalCleaningAssignment(assignment CleaningAssignment, userID int64) string {
	partnerID, ok := cleaningPartnerID(assignment.Week, userID)
	if !ok {
		return cleaningWeekRange(assignment.WeekStartDate)
	}
	return fmt.Sprintf("%s — напарник: %s", cleaningWeekRange(assignment.WeekStartDate), formatUserForUserMessage(partnerID))
}

func formatCleaningReminderEvent(event CleaningReminderEvent) string {
	return fmt.Sprintf(
		"%s — %s — %s + %s — неделя %s",
		event.At.Format("2006-01-02 15:04"),
		event.Reminder.Key,
		formatUserByID(event.Week.Users[0]),
		formatUserByID(event.Week.Users[1]),
		cleaningWeekRange(event.WeekStartDate),
	)
}

func formatCleaningReminderEventsGrouped(events []CleaningReminderEvent) string {
	var sb strings.Builder
	currentWeekStart := ""
	for i, event := range events {
		if event.Week.WeekStart != currentWeekStart {
			if i > 0 {
				sb.WriteString("\n")
			}
			currentWeekStart = event.Week.WeekStart
			sb.WriteString(fmt.Sprintf("**Неделя %s**\n", currentWeekStart))
		}
		sb.WriteString("• ")
		sb.WriteString(formatCleaningReminderEvent(event))
		sb.WriteString("\n")
	}
	return sb.String()
}

func boolStatus(value bool) string {
	if value {
		return "включены"
	}
	return "выключены"
}

func showHelp(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	sendMenuMessage(bot, msg, helpText(isAdmin(msg.From.ID, config)), config)
}

func helpText(admin bool) string {
	if admin {
		return strings.Join([]string{
			"Команды администратора:",
			"Кнопки меню: Календарь, Помощь, Фотоотчет, Пользователи, Логи, Отладка уборки, Админ.",
			"/help — показать список команд",
			"/start — сохранить или обновить информацию о себе",
			"/calendar — показать свое расписание уборок",
			"/list — показать администраторов и зарегистрированных пользователей",
			"/logs — показать последние логи бота",
			"/debug_cleaning — отладка напоминаний об уборке",
			"/admin — админские операции с пользователями и расписанием",
			"",
			"Напоминания об уборке приходят автоматически по расписанию.",
			"После уборки отправьте фото заполненного листка прямо в чат с ботом.",
		}, "\n")
	}

	return strings.Join([]string{
		"Команды:",
		"Кнопки меню: Календарь, Помощь, Фотоотчет.",
		"/help — показать список команд",
		"/start — зарегистрироваться или обновить информацию о себе",
		"/calendar — показать свое расписание уборок",
		"",
		"Напоминания об уборке приходят автоматически по расписанию.",
		"После уборки отправьте фото заполненного листка прямо в чат с ботом.",
	}, "\n")
}

// Показать список
func showUsers(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	mu.Lock()

	var sb strings.Builder
	sb.WriteString("Администраторы:\n")
	if len(config.Admins) == 0 {
		sb.WriteString("не настроены\n")
	} else {
		for _, adminID := range config.Admins {
			sb.WriteString(fmt.Sprintf("• %s\n", formatAdmin(adminID)))
		}
	}

	sb.WriteString("\nЗарегистрированные пользователи:\n")
	if len(store.Users) == 0 {
		sb.WriteString("не обнаружены\n")
	}
	for _, u := range store.Users {
		sb.WriteString(fmt.Sprintf("• %s\n", formatUserWithID(u)))
	}
	text := sb.String()
	mu.Unlock()

	sendMenuMessage(bot, msg, text, config)
}

func formatAdmin(adminID int64) string {
	for _, u := range store.Users {
		if u.ID == adminID {
			return formatUserWithID(u)
		}
	}
	return fmt.Sprintf("%d", adminID)
}

func formatUserWithID(user User) string {
	if user.Username != "" {
		return fmt.Sprintf("@%s (%d)", user.Username, user.ID)
	}
	if user.Name != "" {
		return fmt.Sprintf("%s (%d)", user.Name, user.ID)
	}
	return fmt.Sprintf("%d", user.ID)
}
