Работай в /workspace/routery. Прочитай AGENTS.md и проверь git status --short. Сохраняй изменения пользователя. Routery — библиотека Go. Запускать сервер и открывать порты не требуется.

Проверь готовность среды в Bash:

```bash
cd /workspace/routery || exit 1
export PATH="$PWD/.tools/go/bin:$PWD/.tools/bin:$PATH"
export GOWORK=off CGO_ENABLED=1 GOTOOLCHAIN=local GIT_ALLOW_PROTOCOL=https:file
go version
golangci-lint version
go version -m "$(command -v govulncheck)" | grep -F golang.org/x/vuln
act --version
docker version --format '{{.Server.Os}}/{{.Server.Arch}}'
make modules
```

Сверь версии с go.mod, scripts/setup.sh и scripts/install.sh. Make задаёт PATH проекта сам. Для прямых вызовов в новой оболочке повтори экспорты.

Если отсутствуют инструменты, версии расходятся или изменилась конфигурация установки и кеши устарели, запусти bash scripts/install.sh из корня и повтори проверку. Если Docker недоступен, сообщи, что make act пока недоступен. Продолжай задачи, которым Docker не нужен.

При исправной среде не запускай установку, make check или make act только ради старта. Выбирай проверки по задаче и правилам AGENTS.md.
