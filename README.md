# Tidy Bot

Это  бот-помощник в телеграмме для уборки студии.

Лицензия: [MIT](LICENSE)
Язык: [Go](https://go.dev)
Журнал: [changelog](CHANGELOG.MD)

---

## Запуск

Создайте файл `.env` в папке проекта:

```env
BOT_TOKEN="ТОКЕН"
REGISTRATION_PIN="ПИН-КОД"
```

Также поддерживается формат с `export`:

```env
export BOT_TOKEN="ТОКЕН"
export REGISTRATION_PIN="ПИН-КОД"
```

`REGISTRATION_PIN` обязателен только если в `config.json` включено `"pin_registration_enabled": true`.

Настройки бота лежат в локальном файле `config.json`.

Чтобы не хранить приватные Telegram ID администраторов в репозитории, `config.json` добавлен в `.gitignore`. В репозитории есть только безопасный шаблон `config_template.json`.

Создайте локальный конфиг из шаблона:

```bash
cp config_template.json config.json
```

После этого заполните `config.json`:

```json
{
  "admins": [
    123456789
  ],
  "features": {
    "pin_registration_enabled": true
  }
}
```

`admins` — Telegram ID администраторов. Админы считаются зарегистрированными автоматически.

`pin_registration_enabled` включает или выключает требование PIN-кода при регистрации.

Если поставить `false`, любой пользователь сможет зарегистрироваться командой `/start` без кода. 

Поставьте `true`: тогда новые пользователи смогут регистрироваться только через `/start <код>`.

`users.json` создается и обновляется ботом автоматически.

## Команды

Для пользователей:

```text
/help — показать список команд
/start — зарегистрироваться или обновить информацию о себе
```

Для администраторов:

```text
/help — показать список команд
/start — сохранить или обновить информацию о себе
/list — показать администраторов и зарегистрированных пользователей
```

Запустить бота:

```bash
go run main.go
```

---

<div align="center">

[arshinov.su](arshinov.su)

<div>
