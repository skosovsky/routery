---
id: 0036
title: "Выбирать платформу Docker для make act"
status: blocked
priority: medium
created: 2026-12-31
---

## Зачем

Облачный Docker на AMD64 не исполняет ARM64-контейнеры без эмуляции.

## Что сделать

Выбирать платформу по серверу Docker и сохранить закреплённый образ для обеих архитектур.

## Критерии готовности

Проверить выбор AMD64 и ARM64, отказ для неизвестной платформы и запуск `make act` на коммите реализации.

## Заметки

[Реализация](https://github.com/skosovsky/routery/commit/6915d91a2d194cad20d9d830beab0c1906c011df). Локально прошли `bash -n scripts/act.sh` и `make check`.
Для проверки выбора платформы подменить вывод `docker version` и проверить аргумент
`--container-architecture` у всех трёх вызовов act. Проверены linux/amd64,
linux/arm64 и отказ для linux/s390x. Физического запуска на Apple Silicon не было.

На AMD64 `make act` с act 0.2.97 запустил все три контейнера и прошёл checkout.
PR, main и tag завершились с кодами 1, 1 и 1 при загрузке Go 1.27.5 в setup-go.
В том же образе запрос Node.js к go.dev вернул ECONNREFUSED.
Для завершения проверки нужен доступ из контейнера к источникам Go по HTTPS
и успешный повторный запуск `make act`.
