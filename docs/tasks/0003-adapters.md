---
id: 0003
title: "Экосистема адаптеров (ext-пакеты) для `routery`"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Экосистема адаптеров (ext-пакеты) для `routery`

## Зачем

> ## 1. Общие цели и архитектурные требования
> **Цель:** Создать набор официальных адаптеров для интеграции `routery` с популярными базами данных, брокерами сообщений и протоколами. Адаптеры должны предоставлять готовые к использованию `Executor[Req, Res]` и интеллектуальные политики ретраев (`DefaultRetryPolicy`).
>
> **Архитектурные ограничения для всех `ext`-пакетов:**
> 1. **Изоляция:** Каждый адаптер должен располагаться в собственной директории `routery/ext/<name>` и иметь собственный файл `go.mod`.
> 2. **Нулевое влияние на ядро:** Запрещается добавлять специфичные для БД или протоколов зависимости в корневой `routery/go.mod`.
> 3. **BYOT (Bring Your Own Types):** Там, где это возможно, адаптеры должны позволять пользователю передавать собственные доменные структуры, используя паттерн `Extractor` (по аналогии со `StatementExtractor` в `ext/sql`).
> 4. **Обновленный предикат:** Все функции `DefaultRetryPolicy` должны использовать обновленную сигнатуру ядра: `func(ctx context.Context, req Req, err error) bool`.
>
> ---

## Что сделать

> ## 2. Спецификация пакетов (Scope of Work)
>
> ### 2.1. Пакет `ext/grpc` (gRPC Адаптер)
> **Назначение:** Обертка для gRPC-клиентов с умной обработкой статус-кодов.
> **Зависимости:** `google.golang.org/grpc`, `google.golang.org/grpc/codes`, `google.golang.org/grpc/status`.
>
> **Требования к реализации:**
> * **Интеграция:** Предоставить конструкторы `NewUnaryExecutor` и `NewStreamExecutor` (либо реализовать паттерн Interceptor: `UnaryClientInterceptor` и `StreamClientInterceptor`, которые внутри используют `routery.Executor`).
> * **DefaultRetryPolicy:**
>   * Извлекать gRPC статус через `status.FromError(err)`.
>   * **Ретраить (return true):** `codes.Unavailable`, `codes.DataLoss` (в зависимости от контекста), `codes.DeadlineExceeded` (ТОЛЬКО если запрос помечен как идемпотентный).
>   * **Fail-Fast (return false):** `codes.InvalidArgument`, `codes.Unauthenticated`, `codes.PermissionDenied`, `codes.AlreadyExists`, `codes.NotFound`, `codes.Unimplemented`.
> * **BYOT:** Запросы и ответы gRPC (сгенерированные protobuf-структуры) должны прозрачно прокидываться как `Req` и `Res` в `Executor[Req, Res]`.
>
> ### 2.2. Пакет `ext/redis` (Redis Адаптер)
> **Назначение:** Отказоустойчивые вызовы к Redis.
> **Зависимости:** `github.com/redis/go-redis/v9`.
>
> **Требования к реализации:**
> * **Экстрактор:** Реализовать `CommandExtractor[Req] func(ctx context.Context, req Req) (*redis.Cmd, error)` для маппинга пользовательских структур в команды Redis (аналогично SQL).
> * **Интеграция:** `NewExecutor[Req, Res](client *redis.Client, extractor CommandExtractor[Req]) routery.Executor[Req, Res]`.
> * **DefaultRetryPolicy:**
>   * **Ретраить:** Сетевые ошибки (i/o timeout, EOF), `redis.TxFailedErr` (ошибка оптимистичной блокировки WATCH - ретраить с Jitter).
>   * **Fail-Fast:** Ошибки синтаксиса команд, ошибки авторизации.
>   * **Критично:** `redis.Nil` (Cache Miss) **не является ошибкой для ретрая**. Он должен немедленно возвращаться (return false), чтобы пользовательский `Fallback` мог сходить в основную БД.
>
> ### 2.3. Пакет `ext/mongo` (MongoDB Адаптер)
> **Назначение:** Маршрутизация и ретраи для CRUD-операций MongoDB.
> **Зависимости:** `go.mongodb.org/mongo-driver/mongo`.
>
> **Требования к реализации:**
> * **Интеграция:** Создать адаптеры `NewFindExecutor`, `NewInsertExecutor` и т.д., оборачивающие методы `*mongo.Collection`.
> * **DefaultRetryPolicy:**
>   * **Ретраить:** `mongo.ErrClientDisconnected`, таймауты курсора, сетевые `mongo.CommandError` (например, NetworkTimeout).
>   * **Fail-Fast:** `mongo.WriteException` с кодами вроде `11000` (Duplicate Key), ошибки валидации схемы, ошибки авторизации.
>   * **Транзакции:** Если в `req` передан `mongo.SessionContext` (активная транзакция), политика по умолчанию должна отключать ретраи единичных операций для сохранения консистентности (по аналогии с `InTransaction` флагом из `ext/sql`).
>
> ### 2.4. Пакет `ext/kafka` (Адаптер для Apache Kafka)
> **Назначение:** Надежная публикация (Publishing) сообщений. Роутер применяется **только для Producer**, консюмеры остаются за скобками.
> **Зависимости:** `github.com/segmentio/kafka-go` (или `confluent-kafka-go`).
>
> **Требования к реализации:**
> * **Интеграция:** `NewProducerExecutor(writer *kafka.Writer) routery.Executor[kafka.Message, error]`.
> * **DefaultRetryPolicy:**
>   * **Ретраить:** Ошибки сети, ошибки лидерства (`LeaderNotAvailable`, `ElectionInProgress`), `NotEnoughReplicas`.
>   * **Fail-Fast:** Слишком большое сообщение (`MessageSizeTooLarge`), неверный топик (`UnknownTopicOrPartition` при отключенном auto-create), ошибки сериализации.
> * **Идемпотентность:** В документации к пакету (в `doc.go`) явно указать требование включать идемпотентность на уровне драйвера (Idempotent Producer), так как ретрай по таймауту может привести к дублированию сообщения в брокере.
>
> ### 2.5. Пакет `ext/s3` (Адаптер для AWS S3 / MinIO) - Опционально
> **Назначение:** Отказоустойчивая загрузка и скачивание файлов.
> **Зависимости:** `github.com/aws/aws-sdk-go-v2/service/s3`.
>
> **Требования к реализации:**
> * **Интеграция:** Адаптеры `NewPutObjectExecutor` и `NewGetObjectExecutor`.
> * **Специфика:** Интеграция с `routery` позволит оборачивать S3-вызовы в `Bulkhead` (защита от исчерпания RAM при массовой загрузке файлов) и `Fallback` (переключение на резервный бакет при недоступности основного).
> * **DefaultRetryPolicy:** Ретрай стандартных сетевых ошибок и HTTP 503 (Slow Down от S3).
>
> ---

## Критерии готовности

> ## 3. Критерии приемки (Definition of Done - DoD)
>
> Для каждого нового `ext`-пакета должны быть выполнены следующие условия:
>
> 1. **Структура модуля:** Пакет инициализирован через `go mod init github.com/skosovsky/routery/ext/<name>` и не имеет цикличных зависимостей.
> 2. **Тестирование (не менее 90% покрытия):**
>    * Юнит-тесты для конструкторов (проверка на `nil` клиентов, возврат `ErrInvalidConfig`).
>    * Тестирование `DefaultRetryPolicy` табличными тестами (матрица: "тип ошибки" -> "ожидаемое решение").
>    * Интеграционные тесты с использованием моков драйверов (или testcontainers, если моки недоступны).
> 3. **Безопасность потоков (Concurrency):** Тесты должны запускать Executor из 100+ горутин параллельно для проверки отсутствия гонок (`make test -race`).
> 4. **Документация и примеры:**
>    * Файл `doc.go` с описанием нюансов использования адаптера.
>    * Файл `example_test.go` с примером использования `routery.Apply` поверх нового адаптера.
> 5. **CI/CD:** Пакет должен быть включен в корневой `Makefile` для автоматического прогона линтеров (`golangci-lint`) и тестов.

## Заметки

[Связанная ревизия 3b2ca5c](https://github.com/skosovsky/routery/commit/3b2ca5cc13333853a844befb80e75df93c9faa8d). Историческое задание из `.cursor/docs/task2.md`. [Правила переноса](../history/task-sources/index.md).
