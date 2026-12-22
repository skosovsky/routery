---
id: 0015
title: "Задача 13: исправление замечаний ревью routery"
status: done
priority: medium
created: 2026-12-22
---

# Задача 13: исправление замечаний ревью routery

## Зачем

> Дата: 6 октября 2026. Проверен локальный commit `516396ba5400ad61fdbfb5e4f4870c50d06e422d`, чистый working tree. Закрытый [issue #3](https://github.com/skosovsky/routery/issues/3) сообщает о выпуске v0.5.0, release commit `4749eadf5442c37da1c41b21e570db158f8391fc`. Diff локального HEAD и тега ограничен восемью ext/go.mod: release заменяет local replace/v0.0.0 опубликованной версией. Проверенный runtime source совпадает; consumer installation опубликованных модулей отдельно не запускалась.

## Что сделать

> ## Вывод
>
> Архитектурная основа хорошая: независимый generic core, BYOT, optional model policy и транспортные adapters, явное разделение logical operation/physical attempt, ownership ресурсов, unknown outcome и host-owned quota backend. Переписывать библиотеку целиком или переносить execution в flowy оснований нет.
>
> Но утверждать, что всё завершено качественно, рано. **Найдены девять конкретных дефектов реализации/инструментария, два неоднозначных контракта с воспроизводимым поведением и отдельные недостатки документации.** Штатные тесты и линтер проходят. Основные проблемы — несогласованные гарантии старых combinators и нового execution API, потеря фактов/ошибок на границах, проверка некорректных входов и ясность API.
>
> Подтверждённых P0/P1 не найдено. P2 ниже означает реальный дефект в описанном сценарии, который стоит исправить до расширения применения соответствующего API; это не заявление о воспроизведённом production-инциденте. Два контрактных замечания выделены отдельно, потому что допускают иной явно сформулированный контракт.
>
> ## Проверки и достоверность
>
> Шесть субагентов независимо проверили core; execution/attempt/quota; selection/model/affinity; восемь adapters; архитектуру/границы; документацию/naming. Основной агент сверил выводы, устранил дубли и повторно запустил ключевые repro.
>
> - `make test` — PASS, все девять Go-модулей, с `-race`.
> - `make lint` — PASS, все девять модулей, `0 issues`.
> - Отдельные public-API repro подтвердили cleanup loss, NaN gate, fingerprint collision, HTTP body closure, Mongo partial result loss, quota cancellation wait, partial admission, affinity explanation и deadline mismatch.
> - Циклический Mount воспроизведён субагентом в отдельном процессе с уменьшенным MaxStack; это ускоряет обнаружение fatal stack overflow, не создаёт причину дефекта.
> - Fuzz-команда из Makefile отдельно проверена на SQL: FAIL, поскольку regex выбирает два fuzz targets.
>
> Первоначальный запуск упёрся в sandbox-доступ к системному Go cache. Повтор с `GOCACHE=/tmp/routery-review-gocache` и `GOLANGCI_LINT_CACHE=/tmp/routery-review-lintcache` прошёл; это ограничение среды, не дефект routery. Исходники, issues и релизы не менялись. Live Redis/Mongo/Kafka/AWS deployments не использовались; тестовые doubles подтверждают adapter semantics, не поведение целого production backend. Fuzz campaign не проводилась: проверен конкретный сбой запуска.
>
> ## Подтверждённые дефекты
>
> ### R01 · P2 — combinators теряют ошибки cleanup
>
> Места: [chain.go:33](../../chain.go#L33), [routers.go:32](../../routers.go#L32), [routers.go:171](../../routers.go#L171), [smart.go:55](../../smart.go#L55); корректный контраст — [router.go:81](../../router.go#L81).
>
> `Chain` получает Next с Lifetime, чей Close возвращает ошибку, игнорирует её и вызывает следующий handler. Воспроизведение: `called=1 action=stop cleanupError=false error=<nil>`. Аналогично Fallback выдаёт успех secondary после неудачного закрытия primary; unchecked Close есть и в RetryIf/PredicateFallback.
>
> Это не вопрос поглощения ошибки primary по смыслу fallback: теряется отдельная ошибка принадлежащего композиции cleanup, причём исходный owner уже недоступен вызывающему. Эквивалентный RouteTable dispatch на таком cleanup прекращает выполнение.
>
> **Исправление:** общий discard/close helper, default stop с сохранением partial metadata/owner и `errors.Join`; если best-effort действительно нужен — только явная policy с наблюдаемым outcome. AAA matrix всех combinators: close failure → следующая ветка не выполняется по умолчанию.
>
> ### R02 · P2 — HTTP retry predicate преждевременно закрывает body
>
> Места: [ext/http/retry_policy.go:50](../../ext/http/retry_policy.go#L50), [ext/http/retry_policy.go:106](../../ext/http/retry_policy.go#L106), [routers.go:163](../../routers.go#L163).
>
> `DefaultRetryPolicy(ctx, req, err) && budgetAllowsRetry` закрывает body ответа 503 внутри первого predicate. Второй predicate запрещает повтор; caller получает финальный error response с уже закрытым body. Repro: `closed=true data="" readErr=closed`. Core закрывает отброшенный Lifetime после окончательного решения и уже является владельцем этой операции.
>
> **Исправление:** predicates только классифицируют/разрешают; lifecycle меняет executor после всех gates. Приёмка: дополнительный veto сохраняет final body, обычный retry закрывает intermediate body, cancellation не оставляет owner потерянным. Тесты, сейчас требующие Close внутри predicate, тоже изменить.
>
> ### R03 · P2 — Mongo write adapters теряют partial result при error
>
> Места: [ext/mongo/executor.go:72](../../ext/mongo/executor.go#L72), [ext/mongo/executor.go:92](../../ext/mongo/executor.go#L92), [ext/mongo/executor.go:112](../../ext/mongo/executor.go#L112).
>
> InsertOne/UpdateOne/DeleteOne превращают любое `result + err` в пустой AbortResult. Pinned driver способен возвращать IDs/counts вместе с write-concern error. Repro: `ModifiedCount=1` + replication-timeout WriteException → `HasPayload=false, Payload=nil`.
>
> **Исправление:** сохранить ненулевой SDK result вместе с исходной ошибкой. Не объявлять по этим данным полную durability или разрешение retry; дать consumer факты для reconciliation. Проверить все три writes, nil result и nonnil result+error.
>
> ### R04 · P2 — неоднозначное кодирование binding fingerprint
>
> Место: [binding.go:97](../../binding.go#L97), особенно строка 105.
>
> Paths `[a/b,c,leaf]` и `[a,b/c,leaf]` дают одинаковый fingerprint при остальных равных полях. `strings.Join(path,"/")` уничтожает границы до framed hashing; slash в RouteID не запрещён. Это не криптографическая коллизия. Consumer, использующий fingerprint для идентичности/freshness/cache, не различает разные paths.
>
> **Исправление:** число сегментов + length-framed каждый сегмент или canonical encoding. Не маскировать проблему запретом slash. AAA: обе paths различны, одинаковая path воспроизводима. Отдельный fingerprint topology этим repro не опровергается.
>
> ### R05 · P2 — NaN обходит confidence threshold
>
> Место: [route_table.go:580](../../route_table.go#L580).
>
> Classifier возвращает Matched=true, нужный Key, Confidence=NaN; Case minimum=.95. Проверка `< minimum` ложна, route выполняется как успешный. Аналогично нужно валидировать сам threshold. Это fail-open на malformed signal, не утверждение, что classification является authorization.
>
> **Исправление:** finite validation config на Build и decision при dispatch, typed errors. Определить numeric domain; если [0,1], проверять границы. AAA: NaN, ±Inf, пределы и нормальные значения.
>
> ### R06 · P2 — cyclic Mount вызывает fatal stack overflow
>
> Место: [route_table.go:153](../../route_table.go#L153).
>
> `table.Mount("self",0,nil,table); table.Build()` рекурсивно строит topology без проверки ancestry. Прямой или косвенный цикл завершает процесс runtime fatal error, а Build должен иметь возможность вернуть configuration error.
>
> **Исправление:** DFS recursion stack builder identities и ErrInvalidConfig с cycle path; не запрещать легальный shared subtree/DAG. Проверить direct cycle, A→B→A и повторное использование subtree без цикла.
>
> ### R07 · P2 — ожидание quota mutex не отменяется контекстом
>
> Места: [policy/quota/quota.go:159](../../policy/quota/quota.go#L159), [policy/quota/quota.go:174](../../policy/quota/quota.go#L174), [policy/quota/quota.go:202](../../policy/quota/quota.go#L202), [policy/quota/quota.go:217](../../policy/quota/quota.go#L217).
>
> Session держит mutex во время backend I/O. Первая Settle законно выполняется долго с Background; вторая Settle/Release с уже отменённым контекстом блокируется за ней. После разблокировки может вернуть nil из idempotent fast path. Даже State блокируется; synchronous backend callback в State приведёт к reentry deadlock.
>
> **Исправление:** короткий state mutex, backend call вне него, отдельная context-aware сериализация settlement. Сохранить stable settlement ID и unknown-ack invariants. AAA: cancelled waiter завершается без ожидания независимого backend, State доступен во время I/O, двойной commit не возникает. No-reentry документировать, если его нельзя устранить. Repro не требует нарушения backend cancellation contract: отменён второй, а не первый вызов.
>
> ### R08 · P2 — per-candidate explanation не объясняет affinity rejection
>
> Место: [policy/selection.go:132](../../policy/selection.go#L132).
>
> Required affinity выбирает A; здоровый B проходит eligibility, но исключён affinity. В explanation B остаётся `{Eligible:false, Reason:eligible}`. Dispatch B корректно запрещён; ошибка в обещанной объяснимости и диагностике причины.
>
> **Исправление:** разделить domain eligibility и policy-owned affinity disposition/rejection stage. Не пытаться приводить библиотечный enum к caller Reason. AAA: обычная ineligibility и required affinity mismatch различимы.
>
> ### R09 · P2 — make fuzz не работает для пакета с несколькими fuzz targets
>
> Место: [Makefile:32](../../Makefile#L32), особенно строка 38; [ext/sql/fuzz_test.go:10](../../ext/sql/fuzz_test.go#L10) и [ext/sql/fuzz_test.go:39](../../ext/sql/fuzz_test.go#L39).
>
> Makefile обнаруживает package, затем запускает `go test -fuzz=.`. SQL содержит два targets: команда завершается `-fuzz matches more than one fuzz test`. Аналогичный случай есть в HTTP. Обычный `go test` выполняет seed corpus, но это не полноценный fuzz запуск.
>
> **Исправление:** перечислять отдельные Fuzz names и запускать каждый с anchored selector `-fuzz=^Name$`; build/list ошибки не подавлять. Проверить один/несколько targets и пакет без targets. Необходима короткая smoke-проверка make target в CI.
>
> ## Неоднозначные контракты — поведение доказано, решение нужно закрепить
>
> ### C01 · P2 — partial admission теряет Finish
>
> Места: [policy/execution/boundary.go:197](../../policy/execution/boundary.go#L197) и [policy/execution/boundary.go:222](../../policy/execution/boundary.go#L222).
>
> Host Admit резервирует ресурс, возвращает `Admission{Admitted, Finish}` вместе с post-reservation error. Run выходит до присваивания finish в Receipt; явный Reconcile тоже не вызывает callback. Repro: started=false, finish calls=0. Контракт не описывает, кому принадлежит partial admission на error.
>
> **Предпочтительное решение:** сохранять cleanup/reconciliation owner при partial+error, передавать NotExecuted, объединять ошибки. Unknown reserve acknowledgement остаётся pending, не автоматическим refund. Альтернатива — строгий documented all-or-nothing Admit с обязательной cleanup у host до возврата error; её нужно явно закрепить. Это отдельный вопрос от корректно реализованного владения partial handler result.
>
> ### C02 · P2 — разные effective deadlines для policy и execution
>
> Место: [policy/selection.go:304](../../policy/selection.go#L304); callbacks на строках 128/139.
>
> Context имеет deadline через минуту, Evaluation.Deadline — через час. Context-free Eligible/Rank получают час, хотя validate видит более ранний context deadline. Отмена dispatch работает; неверен доступный budget для caller SLO policy. Repro rank observed `1h0m0s`.
>
> **Решение:** перед callbacks и в ValidatePinned нормализовать к earliest nonzero deadline; либо явно требовать caller normalization и отклонять противоречие. Принять более поздний deadline без пояснения — слабый контракт. Проверить zero explicit, earlier context, earlier explicit.
>
> ## Документация: что исправить
>
> 1. **P2: опасное обещание про Journal.** [policy/execution/race.go:46](../../policy/execution/race.go#L46) говорит «without publishing any result data», но RaceEntry.Result/Snapshot содержат payload, ошибки и общие resource pointers. Это raw in-process view, не безопасная telemetry projection. Исправить Godoc, описать borrowed/shared ownership и host redaction; библиотека сама ничего автоматически не экспортирует.
> 2. **P2: нет минимального входа в core.** [README.md:5](../../README.md#L5) сразу ведёт в сложные policies; пример dispatch содержит неопределённые Req/Payload/matcher. Нужны install/root+ext module map, Go requirement, released versions vs workspace, runnable root Example с двумя caller types. Сейчас executable examples есть у execution/adapters, но не у root onboarding.
> 3. **P2: RetryIf semantics.** [routers.go:41](../../routers.go#L41) не поясняет, что attempts — общее число вызовов, predicate не вызывается после последней попытки, attempts≤0/backoff<0 нормализуются. Prefer clear-break validation и имя maxAttempts; иначе документировать все defaults.
> 4. **P3: устаревшие имена.** [doc.go:14](../../doc.go#L14) упоминает Stop, [README.md:205](../../README.md#L205) — Ignore; реальные helpers — Handled и Ignored.
> 5. **Структура docs.** Дать docs index, stable public contracts и versioned migration; task8–12 diary/closeouts сохранить в docs/history. Подробные lifecycle/migration объяснения полезны, их не удалять ради короткого README.
>
> Документация достаточно подробно описывает partial ownership, replay evidence, quota host responsibilities, unknown completion и SDK nested retries. Проблема не в полном отсутствии документации, а в discoverability и нескольких неверных обещаниях.
>
> ## Отдельный реестр странных решений
>
> Это не дополнительные доказанные runtime bugs. Для каждого указано предлагаемое решение.
>
> | Решение | Что странно / последствия | Рекомендация |
> |---|---|---|
> | Public Router фактически sealed | Snapshot возвращает private tableSnapshot; Mount требует конкретный routerImpl. Публичный interface выглядит расширяемым, но обычный внешний implementation невозможен | Concrete compiled Router; composition-facing маленький Dispatch interface только где реально нужен. Или документировать sealed design |
> | Async дублирует Handled | Generic constructors создают одинаковый результат, очередь/async lifecycle не появляются | Удалить Async как redundant helper; async meaning остаётся caller Kind, не переносить scheduler в core |
> | FirstCompleted | Выбирает первый terminal payload, в том числе открытый stream, а не completed computation | FirstPayload/FirstSuccessfulPayload либо отдельный ясно low-level namespace; показать отличие Race CompleteOnly |
> | Три fallback механизма | Table fallthrough, error fallback и безопасный Sequence имеют разные triggers/guarantees | Таблица выбора API; ErrorFallback с явным predicate или removal unconditional helper под clear break |
> | OnClose ordering | Hook, зарегистрированный во время blocked cleanup, выполняется немедленно; ранее зарегистрированные — после cleanup | Определить close-start vs close-finish; предпочтительно cleanup-complete semantics для resource release. Проверить ownership transfer concurrency |
> | Panic in half-open probe | После внешнего recover breaker может навсегда остаться с probeInFlight | Явный panic contract либо defer bookkeeping + re-panic; не проглатывать panic в фиктивный success |
> | Observer получает Lifetime/aliased metadata | Может закрыть owner или изменить Path; arbitrary payload deep-copy невозможен | Явный borrowed read-only contract и detached metadata; safe projection, где нужна telemetry |
> | Stale unrelated model ломает всю selection | Документированный strict snapshot policy; свежая A недоступна из-за expired B | Сознательно выбрать whole-snapshot strictness или explicit candidate exclusion; не добавлять молчаливый fail-open |
> | policy.Dispatch возвращает zero,nil при NoEligible | Caller теряет различие no dispatch / valid zero без обращения к исходной Selection | Typed DispatchOutcome либо требовать Selected; не выдавать отсутствие за успех |
> | Affinity.Compatible проверяется после exact Key/Scope | Имя authoritative predicate шире реальных полномочий callback | Уточнить exact endpoint pin / AdditionalCompatibility; не расширять affinity по догадке |
> | Redis client не используется | Конструктор требует *redis.Client, но “extractor” сам выполняет команду; мешает естественному ClusterClient/Ring | Либо убрать client и назвать callback CommandInvoker, либо принять узкий Process interface и действительно исполнять command |
> | Неверные config values нормализуются | RetryIf, Timeout, gRPC options скрывают опечатки, тогда как Bulkhead отвергает invalid config | Явные defaults только для zero где задумано, negative values reject; без новой configuration framework |
> | ErrTooManyRequests | Реальная причина — занятые concurrency slots, не rate limit | ErrBulkheadFull; provider 429 оставить adapter reason |
> | S3 error string matching | Подстроки thrott[l]/slow down могут классифицировать произвольную локальную ошибку | Exact typed Smithy codes/status/network errors; unknown остаётся unknown. Replay evidence всё равно обязательно |
> | model error prefix | `routery/model:` не совпадает с import `routery/policy/model` | Малое naming cleanup, без отдельного redesign |
>
> Источники этого реестра: [router.go:6](../../router.go#L6), [route_table.go:268](../../route_table.go#L268), [outcome.go:54](../../outcome.go#L54), [outcome.go:87](../../outcome.go#L87), [smart.go:53](../../smart.go#L53), [lifetime.go:48](../../lifetime.go#L48), [circuit_breaker.go:79](../../circuit_breaker.go#L79), [sink.go:35](../../sink.go#L35), [policy/selection.go:220](../../policy/selection.go#L220), [policy/affinity.go:73](../../policy/affinity.go#L73), [ext/redis/executor.go:22](../../ext/redis/executor.go#L22), [ext/grpc/interceptor.go:95](../../ext/grpc/interceptor.go#L95), [routery.go:24](../../routery.go#L24), [ext/s3/retry_policy.go:63](../../ext/s3/retry_policy.go#L63).
>
> ## Границы библиотеки и overengineering
>
> **Оставить в routery:** generic dispatch/routing, resilience primitives; admission/settlement ports; physical attempt coordination, phase-aware retry/race; policy selection и optional model projection; transport-specific replay/result mapping в ext. Это полезно без AI и без конкретного сервиса.
>
> **Снаружи:** durable logical workflow/checkpoints — flowy; model wire protocol — prompty; разрешение бизнес-действий/tools — host/toolsy; pricing ledger/atomic distributed quota storage — host backend; quality measurement — evaly; observations/export — metry или explicit observer; agent loop — harness. Проверка не показала, что routery уже присвоила эти обязанности.
>
> Большие Sequence/Race и набор callback types сами по себе не доказывают overengineering: они обеспечивают разные факты outcome, cleanup, replay и settlement. Упрощать стоит точки входа и ownership, не удалять safety phases. Не рекомендую новую библиотеку, общий Agent type или объединение всех adapters в core.

## Критерии готовности

> ## Предлагаемый clear-break план
>
> 1. **Корректность:** R01/R02/R03/R07 и C01 — ownership/cleanup/partial result/settlement. Добавить adversarial tests, затем исправить. Сохранить canonical facts при любой ошибке.
> 2. **Валидация и identity:** R04/R05/R06/R08/C02; единый truthful outcome/explanation и effective deadline.
> 3. **API consolidation:** concrete compiled router, единый terminal constructor, чистые predicates, ясные low-level vs policy-aware entry points. Rename только реально вводящих в заблуждение имён; не массовый косметический рефакторинг.
> 4. **Docs/tooling:** runnable root quickstart, package/module map, публичный ownership/retry guide, исправленные Godoc, per-target fuzz smoke. Запуск all-module race/lint + consumer build опубликованного layout вне go.work.
> 5. **Приёмка:** каждый R/C связан с regression test; спорные решения имеют явный keep/change rationale. Новый release только после review исправлений; этот документ release не разрешает и не выполняет.
>
> ## Материалы проверки
>
> Профильные отчёты: [architecture] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/architecture.md`), [core] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/core.md`), [execution] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/execution.md`), [adapters] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/adapters.md`), [selection] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/selection.md`), [docs] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/docs.md`).
>
> Полные логи: [race tests] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/tests.log`), [lint] (внешний материал `ai-libs/reviews/routery-2026-10-06/evidence/lint.log`). Repro-программы сохранены в `ai-libs/reviews/routery-2026-10-06/repro`. Они утверждают наблюдаемое неправильное поведение, поэтому PASS repro-теста означает подтверждение finding, не исправление библиотеки.
>
> Ориентиры по tooling: [Go module release workflow](https://go.dev/doc/modules/release-workflow), [Go modules/workspaces](https://go.dev/ref/mod). Это основания отдельно проверять consumer layout и версии, а не доказательство поломки опубликованного v0.5.0.

## Заметки

[Связанная ревизия de5b85f](https://github.com/skosovsky/routery/commit/de5b85f781a8e1387d6914cb3ca56eedb28c9b2f). Историческое задание из `.cursor/tasks/task13-routery-review-remediation.md`. [Правила переноса](../history/task-sources/index.md).
