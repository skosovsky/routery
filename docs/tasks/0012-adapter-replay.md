---
id: 0012
title: "Согласовать replay, владение запросами и completion во всех адаптерах"
status: done
priority: medium
created: 2026-12-22
---

# 10. Согласовать replay, владение запросами и completion во всех адаптерах

## Зачем

> Приоритет: P1. Статус: Done — принята 100%. Общие ограничения: [README](../history/task-sources/execution-review.md). Финальная интеграция с Sequence зависит от [09](0011-execution.md); проектирование и исправления адаптеров можно начинать независимо.
>
> ## Проверенная основа
>
> | Код | Текущее поведение |
> | --- | --- |
> | `ext/grpc/retry_policy.go`, `DefaultRetryPolicy` | Unavailable/DataLoss/EOF разрешают retry без idempotency; marker проверяется только для DeadlineExceeded |
> | `ext/grpc/interceptor.go`, `normalizeInterceptorOpts` | Неназначенный predicate заменяется этой policy; stream creation имеет отдельный retry path |
> | `ext/mongo/retry_policy.go` | Network/timeout разрешают повтор независимо от конкретной записи; transaction guard уже есть |
> | `ext/redis/retry_policy.go` | EOF/timeout/reset разрешают повтор произвольного extractor, включая изменяющий командный вызов |
> | `ext/s3/executor.go`, `NewPutObjectRouteHandler` | Каждый вызов получает тот же input и consumable Body; `example_test.go` рекомендует внешнее RetryIf |
> | `ext/kafka/retry_policy.go` | Одиночный kafka.Error распознаётся; kafka.WriteErrors не разбирается по сообщениям |
> | `ext/kafka/executor.go` | Nil от MessageWriter превращается в Handled, не различая enqueue и broker delivery |
> | `ext/http/retry_policy.go`, `executor.go` | Уже существуют explicit replay evidence, GetBody/PrepareRequest и response ownership |
> | `ext/sql/retry_policy.go` | Повтор ограничен ErrBadConn вне transaction; не расширять его до произвольных ошибок |
>
> Подтверждены публичными fake-интерфейсами: Mongo `$inc` применился дважды при потерянном ответе; gRPC изменяющий вызов выполнен трижды; S3 после ошибки прочитал на второй попытке пустое тело. Это воспроизведения контракта адаптера, не испытания живых сервисов.

## Что сделать

> ## Требуемый контракт и реализация
>
> ### Разделить классификацию ошибки и разрешение replay
>
> - Для grpc/mongo/redis/kafka/s3 ошибка транспорта сама по себе не разрешает повтор изменяющей операции с Unknown outcome. Без достаточного evidence — запрет повтора либо явный reconcile через execution policy.
> - Определить явные caller inputs для read-only/idempotency/verified deduplication/proven-not-executed, где они нужны. Один идентификатор запроса не доказывает дедупликацию сервером. Не пытаться вывести безопасность из имени RPC, текста SQL, Redis-команды или BSON update.
> - Переиспользовать provider-neutral `attempt.Replay` на уровне execution-композиции; SDK error classification остаётся в ext. Не создавать обязательный глобальный request wrapper и не навязывать core доменную модель tools/agents.
> - Удалить или заменить unsafe DefaultRetryPolicy и обновить interceptor defaults/все примеры. Если остаётся error-only classifier, его API не должен выглядеть как достаточное разрешение retry. Никаких deprecated aliases или opt-in возврата небезопасного default.
> - Сохранить transaction guards, cache-miss/no-doc semantics и консервативность SQL. gRPC DataLoss не считать общей временной ошибкой без отдельного обоснования; established stream не перезапускать после Recv failure.
>
> ### Независимое тело каждой S3 попытки
>
> - Ввести ясный контракт подготовки/factory запроса: каждая попытка и ветка получает отдельный reader с полными исходными байтами. Простая перемотка общего reader не решает fan-out.
> - Неподготовленный consumable body не должен молча повторяться. Ограничения буферизации, close-on-error и ошибки фабрики описать явно; не вводить неограниченное чтение upload в память.
> - Повторяемость bytes и допустимость повторить PutObject — разные условия. Versioning, notifications и неизвестный удалённый эффект не исчезают от одинакового object key.
> - Сохранить существующий Lifetime download body, independent output ownership и cleanup проигравших веток.
>
> ### Kafka batch и completion
>
> - Разбирать реальные `kafka.WriteErrors`: success, permanent failure, transient failure и неизвестный исход отдельных сообщений. Не превращать наличие одной transient ошибки в разрешение повторить весь частично успешный batch.
> - Сохранить per-message facts/ошибки в доступном caller результате; host строит разрешённую следующую попытку и отвечает за deduplication.
> - Минимальная поддерживаемая граница текущего адаптера — синхронный writer с явно описанными гарантиями acknowledgement и временем заимствования Messages/bytes. Enqueue не объявлять remote completion. Async writer и отсутствие ack явно исключить из delivery guarantee; не строить собственный producer/outbox.
> - Узкий MessageWriter не позволяет надёжно проверить конфигурацию произвольной реализации. Закрепить host precondition, а для конкретного SDK проверять лишь фактически доступные настройки. Не обещать автоматическое обнаружение скрытого async режима.
>
> ### Единственный владелец повторов и cancellation
>
> - Документировать внутренние retries SDK/client для каждого адаптера: отключены, учтены через host Coordinator либо явно unobservable. Не утверждать, что один client method всегда равен одной физической сетевой попытке.
> - Добавить композиции с Sequence для обычной операции и ресурсного результата, без обязательной зависимости standalone handler от execution.
> - В `ext/http/retry_policy_test.go`, `TestRetryIfContextCanceledDuringBackoffStopsRetries`, канал сейчас закрывается до WriteHeader и не доказывает вступление в backoff. Синхронизировать тест на соответствующей фазе retry; отдельно определить precedence cancellation/provider-error в `routers.go:RetryIf`.
> - Перед проверкой завершения goroutines закрывать принадлежащие тесту server/connections и ждать конкретных workers. Глобальное NumGoroutine не считать достаточным доказательством утечки.

## Критерии готовности

> ## Приёмка — AAA
>
> - [x] gRPC, Mongo, Redis, Kafka: fake применяет эффект, теряет ответ; без evidence второй эффект отсутствует. С verified deduplication разрешённый repeat проверяется отдельно.
> - [x] Read-only/proven-not-executed сценарии повторяются по объявленному контракту; invalid config и отмена не становятся основанием для retry.
> - [x] S3 первая попытка потребляет body и падает; вторая получает все байты. Параллельные ветки имеют независимые readers; неподдержанный body отклоняется до небезопасного вызова.
> - [x] Kafka одиночные/обёрнутые/batch errors, mixed success и Unknown сохраняются; повтор успешных сообщений не происходит без явного разрешения host.
> - [x] Kafka documented sync/ack contract и контрпример async enqueue не позволяют считать nil доказательством delivery.
> - [x] HTTP/gRPC streaming, SQL/Mongo cursor и S3 download сохраняют владение ресурсом и cancellation. Headers/CloseSend не приравниваются к terminal completion.
> - [x] HTTP cancellation test имеет детерминированные barriers, проверяет отсутствие следующего вызова и завершение конкретных ресурсов без гонки cleanup.
> - [x] Все восемь ext modules, examples, package docs и migration используют только финальные API; в core нет SDK imports.
>
> Проверки: `go test -race ./...` в каждом затронутом ext module и в корне, затем общие gates. Стресс-повтор изменённых concurrency tests дополняет, но не заменяет детерминированные проверки. Не переносить SDK-internal deduplication одного вызова на новый внешний вызов без доказательства.
>
> ## Feature list
>
> ```json
> [
>   {"id":"10-replay","description":"Безопасные replay contracts и defaults во всех адаптерах","passes":true,"notes":"docs/task10-closeout.md; 8/8, независимые completeness/correctness, общие gates PASS"},
>   {"id":"10-bodies","description":"Независимые S3 тела и сохранение resource ownership","passes":true,"notes":"docs/task10-closeout.md; 8/8, независимые completeness/correctness, общие gates PASS"},
>   {"id":"10-kafka","description":"Batch outcomes и явная граница acknowledgement Kafka","passes":true,"notes":"docs/task10-closeout.md; 8/8, независимые completeness/correctness, общие gates PASS"},
>   {"id":"10-composition","description":"Single retry owner, cancellation tests и примеры согласованы","passes":true,"notes":"docs/task10-closeout.md; 8/8, независимые completeness/correctness, общие gates PASS"}
> ]
> ```

## Заметки

[Связанная ревизия 66cd0c3](https://github.com/skosovsky/routery/commit/66cd0c391ab332ee82e7aaa5570444a3b7ed649a). Историческое задание из `.cursor/task/task10-adapters.md`. [Правила переноса](../history/task-sources/index.md).
