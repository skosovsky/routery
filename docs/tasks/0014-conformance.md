---
id: 0014
title: "Сделать интеграционные контракты проверяемыми для пользователей библиотеки"
status: done
priority: medium
created: 2026-12-22
---

# 12. Сделать интеграционные контракты проверяемыми для пользователей библиотеки

## Зачем

> Приоритет: P2. Статус: Done — принята 100%. Общие ограничения: [README](../history/task-sources/execution-review.md). Финальная приёмка зависит от API задач [09](0011-execution.md), [10](0012-adapter-replay.md), [11](0013-routing.md).
>
> ## Проверенная основа
>
> - `policy/quota/quota.go`, Backend: distributed atomicity/idempotency принадлежат backend. Session защищает только локальное состояние одного handle.
> - `policy/quota/adversarial_test.go`: независимые sessions, конфликт finalization, expired handle и изменённый duplicate reserve уже проверяются локальными fixtures. Пользовательский backend не может подключить эти проверки как готовый suite.
> - `policy/execution/example_test.go`, `quota_example_test.go`, `sequence_reset_test.go`: уже есть BYOT model/ordinary examples, reconciliation и nested-attempt fixtures. Их нужно развить, а не создавать параллельный execution abstraction.
> - `observability/logging.go`: callback получает полный Request, raw Err и caller metadata; безопасный PayloadMeta не делает весь Event безопасным для сериализации.
> - `ext/otel/tracing.go`: span явно ограничен handler invocation; TraceResult не содержит payload/owner, defaults публикуют только canonical action и bounded error status.
> - README, таблица Disposition Semantics: строка handler error обещает HasPayload=false, хотя `ValidateRouteResult` сохраняет partial payload/Lifetime. Примеры обработки ошибки должны учитывать cleanup.

## Что сделать

> ## Требуемый результат
>
> ### Переиспользуемая проверка quota backend
>
> - Предоставить opt-in Go testing helper/suite для host implementations Backend, с generic scope/unit/handle/reason и host-owned fixture factory. Testing support изолировать от runtime; не добавлять storage SDK в core.
> - Fixture contract предоставляет отдельные clients/sessions к общему backend, наблюдение ledger для assertions, управляемые lost acknowledgements и expiration. Разделить обязательные проверки и capability-specific scenarios; unsupported fault injection обозначать явно, не выдавать skipped за passed.
> - Покрыть deduplication scope+operation+attempt, mismatched reserve, повтор settlement, конфликт Commit/Release, Pending, overage без обрезания, неизвестный ack и TTL без доказательства нулевого usage.
> - Продемонстрировать обнаружение ошибочной реализации: например, backend с независимыми локальными mutex допускает конфликтующие finalizations. Корректная reference fixture проходит suite.
> - Suite проверяет предъявленную реализацию и fixture; локальный fake не доказывает crash durability реального backend. Описать, как host запускает те же сценарии с реальным хранилищем и перезапуском, не реализуя его здесь.
>
> ### Сквозные executable examples
>
> - Обновить существующие примеры или добавить рядом два независимых сценария: model request и обычная внешняя операция со своими Req/Kind/Reason/Payload.
> - Показать selection/freshness → Boundary/Sequence → явный outcome → resource close → settlement/reconciliation. Включить partial+error, unknown outcome и late completion.
> - Один минимальный сценарий работает без quota backend, OTel, SDK и streaming. Ресурсный сценарий демонстрирует удержание concurrency permit до Close и независимый bounded cleanup context.
> - Показать единственного владельца retries и различие accounted/unobservable nested attempts. Не выдавать mock provider completion за вывод из nil error или headers.
>
> ### Наблюдаемость и документация
>
> - Сохранить privacy defaults ext/otel. Дать host-owned пример корреляции operation/attempt/selection, stream завершения и settlement через существующие Receipt/Trace/Journal/Lifetime.
> - IDs допустимы только по явной host allowlist для trace; не помещать произвольные IDs или request data в metric labels. Проверить отсутствие синтетических секретов в экспортируемых полях.
> - Не удлинять invocation span молча до lifetime. Отдельно показать invocation duration и lifecycle события/длительность, доступные из явных фактов. Journal snapshot не является completion barrier; late losers сохраняются.
> - Logging/metrics callbacks документировать как synchronous, concurrency-safe, bounded и non-panicking; весь Event нельзя автоматически считать redacted. Пример безопасной проекции не сериализует raw request/error.
> - Исправить README disposition/error/cleanup examples, package docs и `docs/migration.md` для финальных breaking changes 09–11. Примеры закрывают canonical owner и при ошибке; не скрывают cleanup/settlement failure без оговорённой политики.
> - Вводная документация объясняет выбор между простым Router/RetryIf и opt-in execution policies, не требует изучить task8 checklist для первого вызова. Не обещать exactly-once remote effects или production readiness на основании coverage.

## Критерии готовности

> ## Приёмка — AAA
>
> - [x] Внешний test package подключает conformance suite со своими типами без доступа к internal fixture routery.
> - [x] Корректный backend fixture проходит; намеренно дефектный обнаруживается проверкой без зависания/случайной гонки. Независимые clients проверяются конкурентно.
> - [x] Lost ack сохраняет identity; Pending/expired reservation не возвращает квоту как zero usage; complete overage передаётся без обрезания; conflicting finalization отклоняется.
> - [x] Все examples компилируются и имеют проверяемый output/assertions; model и ordinary composition не связаны общим доменным типом.
> - [x] Partial result с error освобождается ровно один раз; observability не закрывает owner, не освобождает permit и не выполняет settlement вместо приложения.
> - [x] Без allowlist в telemetry отсутствуют секреты и raw errors; lifecycle example отличает возвращённый stream handle от completion и не теряет late events.
> - [x] Документация не противоречит исполняемым контрактам; изменённые API описаны как clear break, без шима или второго старого пути.
> - [x] `make lint` и `make test` проходят по всем модулям. Фактические результаты и ограничения проверки записаны в closeout задачи; публикация не выполняется.
>
> ## Feature list
>
> ```json
> [
>   {"id":"12-quota","description":"Публичный opt-in quota backend conformance suite","passes":true,"notes":"docs/task12-closeout.md; 8/8, два независимых ревью, общие gates PASS"},
>   {"id":"12-examples","description":"BYOT сквозные примеры value, resource и reconciliation","passes":true,"notes":"docs/task12-closeout.md; 8/8, два независимых ревью, общие gates PASS"},
>   {"id":"12-observation","description":"Безопасная host correlation lifecycle без изменения ownership","passes":true,"notes":"docs/task12-closeout.md; 8/8, два независимых ревью, общие gates PASS"},
>   {"id":"12-docs","description":"README, package contracts и clear-break migration синхронизированы","passes":true,"notes":"docs/task12-closeout.md; 8/8, два независимых ревью, общие gates PASS"}
> ]
> ```

## Заметки

[Связанная ревизия 516396b](https://github.com/skosovsky/routery/commit/516396ba5400ad61fdbfb5e4f4870c50d06e422d). Историческое задание из `.cursor/task/task12-conformance.md`. [Правила переноса](../history/task-sources/index.md).
