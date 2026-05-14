package main

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

const dataFile = "users.json"
const configFileName = "config.json"
const envFileName = ".env"
const botTokenEnv = "BOT_TOKEN"
const registrationPinEnv = "REGISTRATION_PIN"

type FeatureConfig struct {
	PinRegistrationEnabled bool `json:"pin_registration_enabled"`
}

type Config struct {
	Admins   []int64       `json:"admins"`
	Features FeatureConfig `json:"features"`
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

var (
	store Store
	mu    sync.Mutex // Защищает store от одновременной записи
)

func main() {
	loadEnvFile()
	config := loadConfig()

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

	// Запускаем поллинг (бот сам забирает обновления)
	updates := bot.GetUpdatesChan(tgbotapi.NewUpdate(0))
	log.Println("Бот запущен.")

	for update := range updates {
		if update.Message == nil || update.Message.Command() == "" {
			continue // Игнорируем обычные сообщения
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
		case "list":
			if !isAdmin(update.Message.From.ID, config) {
				rejectNonAdmin(bot, update.Message)
				continue
			}
			showUsers(bot, update.Message, config)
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
		"Загружен %s: админов %d, регистрация по PIN: %t",
		configFile,
		len(config.Admins),
		config.Features.PinRegistrationEnabled,
	)
	return config
}

func defaultConfig() Config {
	return Config{
		Features: FeatureConfig{
			PinRegistrationEnabled: true,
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
		bot.Send(tgbotapi.NewMessage(msg.Chat.ID, "Вы администратор. Информация сохранена."))
		return
	}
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
			}
			return
		}
	}

	store.Users = append(store.Users, userFromMessage(msg))
	saveStore()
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
			"/list — показать администраторов и зарегистрированных пользователей",
		}, "\n")
	}

	return strings.Join([]string{
		"Команды:",
		"/help — показать список команд",
		"/start — зарегистрироваться или обновить информацию о себе",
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
