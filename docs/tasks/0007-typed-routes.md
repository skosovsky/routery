---
id: 0007
title: "Типизированный контракт маршрутизации и ключевые маршруты"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Типизированный контракт маршрутизации и ключевые маршруты

## Зачем

> ## 1. Контекст
>
> Источник: GitHub issue #1.
>
> До выполнения задачи публичный контракт уже закрывал базовую декларативную маршрутизацию, вложенные таблицы, приоритеты и запись результата через `ResultRecorder`. Но в реальных хост-приложениях все еще появлялись обходные конструкции:
>
> 1. запись результата маршрута пробрасывается через `context.Context`, указатели или внешние слоты;
> 2. поверх `RouteOutcome` строится второй набор доменных исходов, флагов и проекций;
> 3. точные и префиксные маршруты собираются вручную внутри одного обработчика;
> 4. fallthrough-цепочки описываются как `handled bool` плюс ручная мутация recorder;
> 5. имя маршрута, тип совпадения и приоритет заново склеиваются в логах и трассировке;
> 6. классификация запроса в маршрут выполняется вне библиотеки как набор локальных эвристик.
>
> Цель задачи - сделать эти сценарии первоклассными примитивами `routery`, но не расширять библиотеку за пределы универсального routing/control-flow слоя.

## Что сделать

> ## 2. Архитектурные принципы
>
> 1. **Clear break:** обратную совместимость не сохранять. Если старый API мешает типобезопасному контракту, удалить или заменить его.
> 2. **Универсальность:** в публичном API не должно быть предметных терминов хост-приложений, транспортов, продуктов, внешних сервисов или соседних библиотек.
> 3. **Bring Your Own Types:** типы терминального исхода, причины, payload, ключа маршрута и решения классификации задает пользователь библиотеки.
> 4. **No stringly-typed core:** строковые причины допускаются только как пользовательский тип или как результат явной сериализации. Ядро не должно требовать `ReasonCode string` как основной контракт.
> 5. **Context только для отмены:** `context.Context` не использовать как side-channel для передачи recorder, scope, route metadata или результата.
> 6. **Error только для системного сбоя:** `error` не использовать для `next`, `ignore`, `async`, `no match` или других валидных routing-состояний.
>
> ## 3. Требования к публичному контракту
>
> ### 3.1. Типизированный результат маршрутизации
>
> Ввести новый результат маршрутизации, где отдельно представлены:
>
> 1. действие движка маршрутизации: остановить обход, перейти дальше, прервать выполнение;
> 2. пользовательский тип терминального исхода;
> 3. пользовательский тип причины;
> 4. payload;
> 5. metadata совпавшего маршрута.
>
> Ориентир по форме API:
>
> ```go
> type RouteResult[Kind comparable, Reason comparable, Payload any] struct {
> 	Action     RouteAction
> 	Kind       Kind
> 	Reason     Reason
> 	Payload    Payload
> 	HasPayload bool
> 	Match      RouteMatch
> }
> ```
>
> Точные имена можно изменить при реализации, но контракт должен сохранять разделение между engine action и пользовательским terminal kind.
>
> ### 3.2. Новый handler contract без мутабельного recorder как главного API
>
> Заменить основной leaf-handler контракт на явный `RouteCall` и возвращаемый `RouteResult`:
>
> ```go
> type RouteCall[Req any] struct {
>     Context context.Context
>     Request Req
>     Match   RouteMatch
> }
>
> type RouteHandler[Req any, Kind comparable, Reason comparable, Payload any] func(
>     RouteCall[Req],
> ) (RouteResult[Kind, Reason, Payload], error)
> ```
>
> Требования:
>
> 1. `ActionNext` возвращается как обычный routing-result, а не через `handled bool` и не через `error`.
> 2. `ActionAbort` формируется движком при системной ошибке обработчика.
> 3. Старый recorder-first контракт удалить или оставить только как адаптер миграции внутри пакета, если он не усложняет публичную модель.
>
> ### 3.3. Outcome sink для вложенных и наблюдаемых сценариев
>
> Добавить явный sink для событий маршрутизации:
>
> ```go
> type OutcomeSink[Kind comparable, Reason comparable, Payload any] interface {
> 	Observe(RouteEvent[Kind, Reason, Payload])
> }
> ```
>
> Требования:
>
> 1. `Router.Dispatch` остается простым путем без внешнего sink.
> 2. `Router.DispatchWithSink` принимает sink явно.
> 3. Вложенный dispatch может писать события в тот же sink без `context.WithValue`, указателей и shared mutable slots.
> 4. События наблюдения должны быть отделены от терминального результата dispatch.
> 5. Sink не должен быть обязательным для обычного использования.
>
> ### 3.4. Keyed routing: exact, prefix, longest-prefix
>
> Добавить универсальный builder для маршрутов по ключу:
>
> ```go
> type KeyExtractor[Req any, Key comparable] func(Req) (Key, bool)
> ```
>
> Требования:
>
> 1. Поддержать exact-match маршруты для любого `comparable` ключа.
> 2. Поддержать prefix-match для строковых ключей без доменных допущений.
> 3. Для prefix-match реализовать детерминированный режим `LongestPrefixWins`.
> 4. В `RouteMatch` включать тип совпадения, matched key, prefix и остаток ключа, если они применимы.
> 5. Ручная сортировка prefix-таблиц на стороне хост-приложения должна стать ненужной.
>
> ### 3.5. Chain primitive
>
> Добавить `Chain` как первоклассный primitive для fallthrough-сценариев:
>
> 1. `Chain` принимает набор route handlers и выполняет их до первого terminal result.
> 2. `ActionNext` означает штатный переход к следующему handler.
> 3. Причина `Next` должна быть пользовательским типом, а не строкой.
> 4. Ошибка любого handler прерывает цепочку как системный сбой.
> 5. Chain должен работать как обычный handler и быть совместим с route table, middleware и sink.
>
> ### 3.6. Route metadata для middleware и observability
>
> Ввести `RouteMatch` как часть результата и событий:
>
> ```go
> type RouteMatch struct {
>     RouteID           RouteID
>     Path              []RouteID
>     Priority          int
>     Depth             int
>     Kind              MatchKind
>     Key               string
>     Prefix            string
>     Remainder         string
>     DecisionReason    any
>     HasDecisionReason bool
> }
> ```
>
> Требования:
>
> 1. Metadata заполняется движком маршрутизации, а не руками в хост-приложении.
> 2. Middleware и observability callbacks получают metadata без чтения из `context.Context`.
> 3. Наблюдаемые callbacks должны уметь строить имя операции и атрибуты из `RouteMatch`.
> 4. Для nested route table metadata должна сохранять путь маршрута или достаточный набор route ids для диагностики.
> 5. Для decision routes причина классификатора должна быть доступна из metadata через typed helper.
>
> ### 3.7. Typed route decisions
>
> Добавить универсальный primitive для маршрутизации по решению классификатора:
>
> ```go
> type RouteDecision[Key comparable, Reason comparable] struct {
> 	Key        Key
> 	Matched    bool
> 	Confidence float64
> 	Reason     Reason
> }
> ```
>
> Требования:
>
> 1. Библиотека предоставляет только generic decision contract и route binding.
> 2. Сам классификатор поставляет пользователь библиотеки.
> 3. Decision-route может участвовать в обычной route table и chain.
> 4. Confidence не должен менять семантику сам по себе: threshold задается пользователем через builder option или matcher.
> 5. Причина решения должна быть наблюдаемой частью route metadata, чтобы handler, sink и observability видели одну и ту же классификацию.
> 6. В API и документации не должно быть предметных названий конкретных сценариев.
>
> ## 4. Что не входит в задачу
>
> 1. Не добавлять доменные адаптеры.
> 2. Не добавлять зависимости в корневой модуль.
> 3. Не описывать в документации конкретные хост-приложения, соседние библиотеки, внешние сервисы или их модели данных.
> 4. Не сохранять старые публичные интерфейсы только ради обратной совместимости.

## Критерии готовности

> ## 5. Критерии приемки
>
> 1. Старый `RouteOutcome`-контракт удален или заменен на `RouteResult`, который не требует `ReasonCode string` как основной API.
> 2. В тестах есть минимум два пользовательских enum-типа: один для terminal kind, один для reason.
> 3. `context.WithValue` не используется для результата, recorder, sink, route scope или metadata.
> 4. Есть тесты для exact routing, prefix routing и `LongestPrefixWins`.
> 5. Есть тесты для nested routing с общим `OutcomeSink`.
> 6. Есть тесты для `Chain`: terminal stop, full fallthrough, handler error, propagation of typed reason.
> 7. Middleware и observability callbacks получают `RouteMatch` без ручной сборки имени маршрута снаружи.
> 8. Документация показывает generic примеры без названий внешних библиотек и без версий.
> 9. Все тесты оформлены по AAA.
> 10. Перед релизом проходят:
>     - `make lint`
>     - `make test`
>
> ## 6. Релиз
>
> Изменение существенное и ломает публичный контракт. Релиз выполнять через:
>
> ```bash
> make release-break
> ```
>
> `make release-patch` для этой задачи не использовать.
>
> ## 7. Closeout для GitHub issue
>
> После реализации issue закрывается.
>
> В комментарии при закрытии авторам issue нужно указать, что теперь нужно изменить в их коде:
>
> 1. убрать передачу recorder/result scope через `context.Context`, указатели и внешние slots;
> 2. заменить локальные outcome-структуры, bool-флаги и строковые reason codes на типизированный `RouteResult`;
> 3. заменить ручные exact/prefix таблицы на keyed routes с deterministic `LongestPrefixWins`;
> 4. заменить `handled bool` chains на `Chain` с typed `ActionNext`;
> 5. перестать вручную склеивать route metadata для логов и трассировки: использовать `RouteMatch`;
> 6. если маршрут выбирается классификатором, перенести это в typed route decision primitive, оставив саму классификацию на стороне приложения;
> 7. читать причину classifier decision из route metadata через typed helper, а не дублировать ее в side-channel.

## Заметки

[Связанная ревизия b183014](https://github.com/skosovsky/routery/commit/b18301455c3dea5bac899489a360f2f2229b682e). Историческое задание из `.cursor/docs/task6.md`. [Правила переноса](../history/task-sources/index.md).
