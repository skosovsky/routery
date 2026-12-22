---
id: 0013
title: "Обеспечить детерминированность маршрутизации и актуальность оснований выбора"
status: done
priority: medium
created: 2026-12-22
---

# 11. Обеспечить детерминированность маршрутизации и актуальность оснований выбора

## Зачем

> Приоритет: P2. Статус: Done — принята 100%. Общие ограничения: [README](../history/task-sources/execution-review.md). Зависимостей нет.
>
> ## Проверенная основа и воспроизведения
>
> 1. `circuit_breaker.go`, `beforeRequest/afterRequest`: completion обрабатывается по текущему общему state без поколения и принадлежности probe. A стартует при closed; B открывает breaker; C становится half-open probe; старый success A закрывает breaker. Новый D допускается, хотя C ещё выполняется. Подтверждено каналами с разрешённым resetTimeout=0.
> 2. `route_table.go`, `Build`, SortStableFunc: prefix/prefix сравниваются по длине при LongestPrefixWins, остальные пары — по priority. Prefix `a` priority=100, predicate priority=50 с Next, prefix `abc` priority=0 образуют нетранзитивное сравнение. Для `abc` сейчас выигрывает `a`. Вычитание priority дополнительно допускает int overflow.
> 3. `route_table.go`, `fingerprintTable`: nested table не включена. Добавление дочернего route под тем же mount меняет dispatch при прежнем fingerprint. Это изменение topology, не исключённая из контракта identity функции.
> 4. `policy/model/model.go`: совпадение Quality.Task и Request.Task проверяется только при MinimumQuality. `effectiveEstimates/withDefaults` могут передать rank свежую quality другой задачи. Mandatory floor не обходится; дефект относится к sanitization optional ranking inputs.

## Что сделать

> ## Требуемый контракт и реализация
>
> ### Circuit breaker
>
> - Связать admission/completion с поколением breaker и конкретной half-open пробой. Устаревший результат не завершает новую probe и не меняет её состояние.
> - Зафиксировать переходы для success, failure, cancellation и ошибок, исключённых isFailure. Сохранить единственную активную half-open probe по объявленному контракту.
> - Не удерживать mutex при вызове next или пользовательского failure classifier. Не менять breaker в mandatory distributed health service; stream-level remote health остаётся отдельной host policy.
>
> ### Порядок маршрутов
>
> - Сначала описать единый транзитивный порядок для exact/prefix/predicate/mount, priority и declaration ties. Явно определить область LongestPrefixWins и смешанные группы; при неоднозначности менять API, а не сохранять циклический comparator.
> - Если обещано преимущество longest prefix в одной области выбора, третий маршрут не должен его случайно отменять. Допустима явная группировка при описанном порядке между группами.
> - Сравнивать priority без переполнения. Сохранить deterministic ties, fallthrough, fallback и memoization classifier в пределах одного dispatch.
>
> ### Snapshot и freshness
>
> - Fingerprint отражает полную вложенную статическую topology, порядок и routing options, влияющие на dispatch, включая наличие fallback. Использовать однозначное структурное кодирование, не склейку неоднозначных полей.
> - Исключение identity matcher/handler functions остаётся явным: hash topology не является hash поведения произвольного кода или caller descriptors.
> - Сохранить immutable built snapshots и атомарную публикацию registry. Изменение builder/subtree не меняет уже построенный snapshot, но влияет на fingerprint новой сборки.
> - Проверить composition с RouteBinding/freshness и runtime registry; не вводить второй registry или автоматический rebind.
>
> ### Task-scoped quality
>
> - В model adapter optional Quality, включая defaults, попадает в rank только для текущего Request.Task и при валидной freshness/provenance. Отсутствующая/несовпадающая task не превращается в универсальную quality.
> - Сохранить separate mandatory floor: defaults не заменяют доказательство обязательного качества. Не навязывать rank weights, модельный каталог, eval dataset или quality API generic selector.
> - Сохранить текущую fail-closed семантику ошибки stale descriptor всего selection; задача не добавляет best-effort режим.

## Критерии готовности

> ## Приёмка — AAA
>
> - [x] Старый success/failure до открытия breaker не завершает новую half-open probe; новый запрос отклонён до завершения настоящей пробы. Проверены оба порядка конкурентных completion.
> - [x] Cancelled/неучитываемая ошибка probe не оставляет breaker навечно занятым; failure classifier не вызывается под внутренним lock.
> - [x] Mixed-route regression выбирает маршрут по новому явному контракту. Табличные/property tests проверяют транзитивность порядка, stable ties и крайние int priority.
> - [x] Изменения nested ID/priority/key/mount/fallback/routing option меняют topology fingerprint; одинаковые независимые сборки дают одинаковый fingerprint.
> - [x] Старый snapshot сохраняет dispatch и fingerprint после изменения builder/registry; freshness обнаруживает изменение вложенного snapshot.
> - [x] Optional/default quality другой task исключена из rank; валидная quality текущей task доступна. Mandatory floor и temporal checks не ослаблены.
> - [x] Публичные примеры и docs отражают окончательный порядок и fingerprint semantics, заменённый comparator/API удалён без compatibility режима.
>
> Проверки: `go test -race . ./policy ./policy/model`, затем общие gates. Concurrency tests используют каналы; routing/fingerprint тесты сравнивают наблюдаемый dispatch и snapshot, а не повторяют алгоритм хэширования в assertions.
>
> ## Feature list
>
> ```json
> [
>   {"id":"11-breaker","description":"Поколения и ownership half-open probe","passes":true,"notes":"docs/task11-closeout.md; 7/7, два независимых ревью, общие gates PASS"},
>   {"id":"11-order","description":"Транзитивный полный порядок маршрутов","passes":true,"notes":"docs/task11-closeout.md; 7/7, два независимых ревью, общие gates PASS"},
>   {"id":"11-snapshot","description":"Полная topology fingerprint и immutable snapshots","passes":true,"notes":"docs/task11-closeout.md; 7/7, два независимых ревью, общие gates PASS"},
>   {"id":"11-quality","description":"Task-scoped sanitization optional и default quality","passes":true,"notes":"docs/task11-closeout.md; 7/7, два независимых ревью, общие gates PASS"}
> ]
> ```

## Заметки

[Связанная ревизия 283b39d](https://github.com/skosovsky/routery/commit/283b39dea5099409b2ab9af9cb83787c532dd24c). Историческое задание из `.cursor/task/task11-routing.md`. [Правила переноса](../history/task-sources/index.md).
