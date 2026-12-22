---
id: 0002
title: "Расширение библиотеки `routery` до полноценного Resiliency-фреймворка"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Расширение библиотеки `routery` до полноценного Resiliency-фреймворка

## Зачем

> ## 1. Цели и задачи
> **Цель:** Дополнить ядро маршрутизации и отказоустойчивости недостающими паттернами для работы в Highload-системах, сохраняя философию The Go Way, BYOT (Bring Your Own Types) и Zero-Dependency в корневом модуле.
>
> **Задачи:**
> 1. Расширить сигнатуру предиката `RetryIf` для доступа к контексту и запросу (Breaking Change).
> 2. Внедрить Jitter в алгоритм Backoff для предотвращения проблемы Thundering Herd.
> 3. Разработать паттерн Circuit Breaker (Fail-Fast).
> 4. Разработать паттерн Bulkhead (Ограничение конкурентности).
> 5. Создать официальный модуль-адаптер для интеграции с OpenTelemetry.
>
> ---

## Что сделать

> ## 2. Требования к реализации (Scope of Work)
>
> ### Задача 1: Расширение контекста предиката в `RetryIf` (Breaking Change)
> **Проблема:** В текущей реализации `func(error) bool` невозможно принимать решения о ретрае на основе тела запроса (например, идемпотентности) или состояния контекста без создания костыльных типов-оберток над ошибками.
> **Решение:**
> 1. Изменить сигнатуру предиката:
>    ```go
>    type RetryPredicate[Req any] func(ctx context.Context, req Req, err error) bool
>    ```
> 2. Обновить `RetryIf` в `routery/routers.go` для использования новой сигнатуры.
> 3. Рефакторинг `ext/http`:
>    - Удалить приватную структуру `requestError`.
>    - Переписать `DefaultRetryPolicy`, чтобы он принимал `ctx`, `req *http.Request`, `err error` и напрямую проверял методы и тела запросов на возможность повтора.
> 4. Рефакторинг `ext/sql`: Обновить `DefaultRetryPolicy` для соответствия новой сигнатуре.
>
> ### Задача 2: Внедрение Jitter в `RetryIf` Backoff
> **Проблема:** Экспоненциальный рост таймаутов (`doubled := current * 2`) абсолютно детерминирован, что вызывает пиковые перегрузки при одновременном ретрае множества горутин.
> **Решение:**
> 1. Изменить функцию `growBackoff(current time.Duration)` в `routery/routers.go`.
> 2. Использовать пакет `math/rand/v2` (потокобезопасный, доступен с Go 1.22).
> 3. Реализовать алгоритм Equal Jitter (или Full Jitter), чтобы итоговый backoff состоял из фиксированной половины и случайной половины от расчетного окна.
> 4. Убедиться в отсутствии переполнений `time.Duration`.
>
> ### Задача 3: Реализация Middleware `CircuitBreaker`
> **Проблема:** Отсутствие механизма Fail-Fast для защиты упавших внешних систем.
> **Решение:**
> 1. Разработать Middleware со следующей сигнатурой:
>    ```go
>    func CircuitBreaker[Req any, Res any](
>        failureThreshold int,
>        resetTimeout time.Duration,
>        isFailure func(error) bool, // Опционально: какие ошибки считаем фатальными
>    ) Middleware[Req, Res]
>    ```
> 2. **State Machine:** Реализовать состояния `Closed` (запросы идут), `Open` (запросы блокируются, возвращается `ErrCircuitOpen`), `Half-Open` (пропускается 1 тестовый запрос после истечения `resetTimeout`).
> 3. **Потокобезопасность:** Использовать `sync.RWMutex` или `atomic` для счетчиков ошибок и состояний, так как Middleware будет шариться между горутинами.
>
> ### Задача 4: Реализация Middleware `Bulkhead`
> **Проблема:** Опасность исчерпания ресурсов (горутин, сокетов) при зависании внешнего сервиса.
> **Решение:**
> 1. Разработать Middleware для изоляции ресурсов:
>    ```go
>    func Bulkhead[Req any, Res any](limit int) Middleware[Req, Res]
>    ```
> 2. **Логика работы:**
>    - Использовать буферизованный канал `make(chan struct{}, limit)` как семафор.
>    - Если канал заполнен, мгновенно возвращать заранее объявленную ошибку `ErrTooManyRequests` (без блокировки).
>    - Если в процессе ожидания захвата семафора отменяется `ctx` — возвращать `ctx.Err()`.
>
> ### Задача 5: Модуль `ext/otel` (OpenTelemetry)
> **Проблема:** Отсутствие стандартной интеграции для распределенной трассировки.
> **Решение:**
> 1. Создать новую директорию `routery/ext/otel` с отдельным `go.mod`.
> 2. Подключить зависимости `go.opentelemetry.io/otel` и `go.opentelemetry.io/otel/trace`.
> 3. Разработать `Middleware` для трассировки:
>    ```go
>    func Tracing[Req any, Res any](tracer trace.Tracer, spanName string) routery.Middleware[Req, Res]
>    ```
> 4. **Поведение:** - Создавать Span перед вызовом `next.Execute()`.
>    - Если `err != nil`, записывать `span.RecordError(err)` и устанавливать статус `codes.Error`.
>    - Завершать Span (`span.End()`) после выполнения.
>
> ---

## Критерии готовности

> ## 3. Нефункциональные требования (NFR) и DoD (Definition of Done)
>
> 1. **Зависимости:** - Корневой модуль `routery/go.mod` **не должен** получить новых внешних зависимостей.
>    - Зависимости OTel допускаются только в `routery/ext/otel/go.mod`.
> 2. **Качество кода:** - 100% покрытие новых `Middleware` юнит-тестами.
>    - Прохождение всех проверок Makefile: `make lint`, `make test`, `make race`, `make bench`.
>    - Fuzz-тесты для State Machine в `CircuitBreaker`.
> 3. **Документация:**
>    - Обновить `routery/README.md`, добавив описания `CircuitBreaker` и `Bulkhead`.
>    - Написать `Example`-функции (в `example_test.go`) для каждого нового паттерна.
> 4. **Конкурентность:**
>    - Все новые Middleware должны проходить строгие тесты на `race conditions` с одновременным доступом из сотен горутин (аналогично тесту `TestRoundRobinSupportsConcurrentCalls`).

## Заметки

[Связанная ревизия 9ea8eca](https://github.com/skosovsky/routery/commit/9ea8ecacbb2296e3213ba0debee2acf78e4a9d83). Историческое задание из `.cursor/docs/task1.md`. [Правила переноса](../history/task-sources/index.md).
