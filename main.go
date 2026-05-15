package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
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
const botTokenEnv = "BOT_TOKEN"
const registrationPinEnv = "REGISTRATION_PIN"
const maxAdminLogEntries = 100

type FeatureConfig struct {
	PinRegistrationEnabled   bool `json:"pin_registration_enabled"`
	CleaningRemindersEnabled bool `json:"cleaning_reminders_enabled"`
}

type CleaningConfig struct {
	Timezone          string         `json:"timezone"`
	RegulationPDFPath string         `json:"regulation_pdf_path"`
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
	SentCleaningReminders map[string]bool `json:"sent_cleaning_reminders"`
	AdminLogs             []AdminLogEntry `json:"admin_logs"`
}

type AdminLogEntry struct {
	Time    string `json:"time"`
	Level   string `json:"level"`
	Message string `json:"message"`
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
		if update.Message == nil || update.Message.Command() == "" {
			continue // Игнорируем обычные сообщения
		}

		config := getCurrentConfig()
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
			showAdminLogs(bot, update.Message)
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
			Timezone: "Europe/Moscow",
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
		SentCleaningReminders: make(map[string]bool),
	}

	data, err := os.ReadFile(stateFileName)
	if err != nil {
		return
	}

	if err := json.Unmarshal(data, &appState); err != nil {
		log.Printf("Ошибка чтения %s: %v", stateFileName, err)
		appState.SentCleaningReminders = make(map[string]bool)
		return
	}

	if appState.SentCleaningReminders == nil {
		appState.SentCleaningReminders = make(map[string]bool)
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
				bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Вы администратор. Информация обновлена."))
				return
			}
			bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Вы уже зарегистрированы."))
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
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Вы администратор. Информация сохранена."))
		return
	}
	addAdminLog("INFO", "Пользователь зарегистрирован: %s", formatUserWithID(store.Users[len(store.Users)-1]))
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Регистрация прошла успешно"))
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

	if _, err := bot.Send(tgbotapi.NewMessage(job.UserID, cleaningReminderText(job))); err != nil {
		log.Printf("Не удалось отправить напоминание об уборке пользователю %d: %v", job.UserID, err)
		addAdminLog("WARN", "Не удалось отправить напоминание %s за неделю %s пользователю %d", job.Reminder.Key, job.Week.WeekStart, job.UserID)
		return
	}

	addAdminLog("INFO", "Напоминание отправлено: %s, неделя %s, получатель %s", job.Reminder.Key, job.Week.WeekStart, formatUserByID(job.UserID))
	sendCleaningRegulationPDF(bot, job.UserID, job, config)
	markCleaningReminderSent(key)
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
		return strings.Join([]string{
			"Неделя уборки началась",
			fmt.Sprintf("Ваша неделя уборки студии: %s.", weekRange),
			fmt.Sprintf("Напарник: %s.", partner),
			"Согласуйте время с напарником и уберите студию по регламенту в один из дней с понедельника по субботу.",
		}, "\n")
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
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, calendarText(msg.From.ID, isAdmin(msg.From.ID, config), config, time.Now().In(loc), loc)))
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
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, cleaningDebugText(config, time.Now().In(loc), loc)))
		return
	}

	if len(args) == 3 && args[0] == "preview" {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, cleaningReminderPreviewText(config, args[1], args[2], loc)))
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

	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, cleaningDebugUsage()))
}

func showAdminLogs(bot *tgbotapi.BotAPI, msg *tgbotapi.Message) {
	limit := 20
	args := strings.Fields(msg.CommandArguments())
	if len(args) > 0 {
		if parsed, err := strconv.Atoi(args[0]); err == nil {
			limit = parsed
		}
	}

	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, adminLogsText(limit)))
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
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, errText))
		return
	}

	if _, err := bot.Send(tgbotapi.NewMessage(msg.Chat.ID, cleaningReminderText(job))); err != nil {
		log.Printf("Не удалось отправить тестовое напоминание об уборке пользователю %d: %v", msg.Chat.ID, err)
		addAdminLog("WARN", "Не удалось отправить тестовое напоминание %s за неделю %s админу %d", reminderKey, weekStart, msg.From.ID)
		return
	}

	addAdminLog("INFO", "Тестовое напоминание отправлено админу %d: %s, неделя %s", msg.From.ID, reminderKey, weekStart)
	sendCleaningRegulationPDF(bot, msg.Chat.ID, job, config)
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
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, err.Error()))
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err)))
		addAdminLog("WARN", "Не удалось сохранить config.json после shift %s", weekStart)
		return
	}
	setCurrentConfig(nextConfig)
	notifyCleaningScheduleShift(bot, shifts)

	addAdminLog("INFO", "Расписание уборки сдвинуто с недели %s: недель изменено %d, админ %d", weekStart, len(shifts), msg.From.ID)
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("Готово. Сдвинуто недель: %d. Участникам отправлены уведомления.", len(shifts))))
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
			if _, err := bot.Send(tgbotapi.NewMessage(userID, text)); err != nil {
				log.Printf("Не удалось отправить уведомление о сдвиге расписания пользователю %d: %v", userID, err)
				addAdminLog("WARN", "Не удалось отправить уведомление о сдвиге расписания пользователю %d", userID)
			}
		}
	}
}

func swapCleaningUsersCommand(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, weekStart, leftRaw, rightRaw string, loc *time.Location) {
	leftID, err := strconv.ParseInt(leftRaw, 10, 64)
	if err != nil {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Неверный USER_ID_A. Используйте числовой Telegram ID."))
		return
	}
	rightID, err := strconv.ParseInt(rightRaw, 10, 64)
	if err != nil {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Неверный USER_ID_B. Используйте числовой Telegram ID."))
		return
	}

	nextConfig, changes, err := swapCleaningUsers(getCurrentConfig(), weekStart, leftID, rightID, loc)
	if err != nil {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, err.Error()))
		return
	}

	if err := saveConfig(nextConfig); err != nil {
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("Не удалось сохранить %s: %v", configFileName, err)))
		addAdminLog("WARN", "Не удалось сохранить config.json после swap %d %d", leftID, rightID)
		return
	}
	setCurrentConfig(nextConfig)
	notifyCleaningScheduleSwap(bot, changes)

	addAdminLog("INFO", "Пользователи обменены через неделю %s: %d <-> %d, админ %d", weekStart, leftID, rightID, msg.From.ID)
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, fmt.Sprintf("Готово. Изменено недель: %d. Участникам отправлены уведомления.", len(changes))))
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
			if _, err := bot.Send(tgbotapi.NewMessage(userID, text)); err != nil {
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

		sb.WriteString("\nДля ")
		sb.WriteString(formatUserByID(userID))
		sb.WriteString(":\n")
		sb.WriteString(cleaningReminderText(job))
		if path, ok := cleaningRegulationPDFPath(job, config); ok {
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
	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, helpText(isAdmin(msg.From.ID, config))))
}

func helpText(admin bool) string {
	if admin {
		return strings.Join([]string{
			"Команды администратора:",
			"/help — показать список команд",
			"/start — сохранить или обновить информацию о себе",
			"/calendar — показать свое расписание уборок",
			"/list — показать администраторов и зарегистрированных пользователей",
			"/logs — показать последние логи бота",
			"/debug_cleaning — отладка напоминаний об уборке",
			"",
			"Напоминания об уборке приходят автоматически по расписанию.",
		}, "\n")
	}

	return strings.Join([]string{
		"Команды:",
		"/help — показать список команд",
		"/start — зарегистрироваться или обновить информацию о себе",
		"/calendar — показать свое расписание уборок",
		"",
		"Напоминания об уборке приходят автоматически по расписанию.",
	}, "\n")
}

// Показать список
func showUsers(bot *tgbotapi.BotAPI, msg *tgbotapi.Message, config Config) {
	mu.Lock()
	defer mu.Unlock()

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

	bot.Send(tgbotapi.NewMessage(msg.Chat.ID, sb.String()))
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
