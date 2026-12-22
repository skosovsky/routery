---
id: 0008
title: "Проекции исходов, привязки маршрутов и runtime registry"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Проекции исходов, привязки маршрутов и runtime registry

## Зачем

> ## 1. Контекст
>
> Источник: GitHub issue #2.
>
> После перехода на типизированный `RouteResult`, `RouteMatch`, `OutcomeSink`, keyed routing, decision routes и `Chain` в хост-приложениях все еще остаются обходные конструкции вокруг границ маршрутизации:
>
> 1. терминальный исход маршрута вручную проецируется в отдельную транспортную или workflow-модель;
> 2. политика ошибок маршрута дублируется рядом с dispatch-кодом;
> 3. позднее routing-решение вручную связывается с payload, snapshot состояния, branch key и observability attributes;
> 4. recover/suppress/error preflight flows описываются повторяющимися `switch`-таблицами;
> 5. mutable runtime registration живет отдельно от декларативной route table и требует ручной invalidation/rebuild.
>
> Цель задачи - добавить универсальные primitives для этих сценариев, не превращая `routery` в framework и не добавляя предметные адаптеры в ядро.

## Что сделать

> ## 2. Архитектурные принципы
>
> 1. **Clear break:** обратную совместимость не сохранять. Если новый контракт требует изменения существующих типов или builder API, выбрать более чистую модель.
> 2. **Универсальность:** публичный API не должен содержать термины конкретных продуктов, транспортов, сценариев, внешних сервисов или соседних библиотек.
> 3. **Bring Your Own Types:** caller задает типы terminal kind, reason, payload, projection, route key, branch key, binding и action.
> 4. **Separation of concerns:** routing decision, terminal outcome, projection metadata, observation event и recovery action должны быть разными контрактами.
> 5. **No hidden state:** не передавать projection, binding, snapshot, registry state или observation metadata через `context.Context`.
> 6. **Error только для системного сбоя:** recover/suppress/no-match/degraded/next остаются typed results или typed actions, а не `error`.
>
> ## 3. Требования к публичному контракту
>
> ### 3.1. Outcome projection и error policy
>
> Добавить универсальный контракт проекции результата dispatch в caller-owned модель:
>
> ```go
> type OutcomeProjector[Kind comparable, Reason comparable, Payload any, Projection any] interface {
>     Project(RouteResult[Kind, Reason, Payload]) (Projection, ProjectionMeta, error)
> }
> ```
>
> Точные имена можно изменить при реализации, но должны сохраниться свойства:
>
> 1. `Project` работает с canonical `RouteResult`, а не с локальной shadow-структурой.
> 2. `ProjectionMeta` содержит action, terminal kind, reason, route metadata и безопасное описание payload без требования сериализовать payload целиком.
> 3. Проекция не меняет routing semantics и не пишет observation events сама по себе.
> 4. Ошибка projection считается системным сбоем projection layer, а не валидным routing outcome.
> 5. Добавить `ErrorPolicy`, которая типизированно отображает dispatch/projection/system errors в caller-owned result или action.
> 6. `ErrorPolicy` не должен требовать строковых reason codes и не должен знать о конкретных transport/status моделях.
> 7. Документация должна показать, как убрать локальные `ToXResult` / `RouteErrorToXResult`-адаптеры в пользу projector + policy.
>
> ### 3.2. Route binding и snapshot
>
> Добавить primitive для связывания routing decision с caller-owned typed binding:
>
> ```go
> type RouteBinding[Branch comparable, Binding any] struct {
>     Branch  Branch
>     Binding Binding
>     Snapshot RouteSnapshot
> }
> ```
>
> Точные имена можно изменить при реализации.
>
> Требования:
>
> 1. Binding должен быть результатом routing layer, а не ручной мутацией внешнего state object.
> 2. Binding может содержать branch key, profile/tool/prompt-like payloads как caller-owned типы без знания ядра об их смысле.
> 3. `RouteSnapshot` фиксирует достаточную информацию для audit/rebind: route ids, match kind, decision metadata, input fingerprint или caller-supplied revision.
> 4. Добавить policy для stale input validation: caller задает проверку актуальности snapshot перед rebind/resume.
> 5. Binding должен проходить через `RouteResult.Payload` или отдельный typed helper без потери generic API.
> 6. Middleware, sink и observability callbacks должны видеть один canonical route binding/snapshot, а не набор side-channel attributes.
> 7. В API не должно быть специальных терминов agentic frameworks, графов или конкретных workflow engines.
>
> ### 3.3. Decision table / FSM routing
>
> Добавить reusable decision-table primitive для typed preflight/recovery flows:
>
> ```go
> type DecisionTable[Input any, Action comparable, Reason comparable] interface {
>     Decide(Input) DecisionResult[Action, Reason]
> }
> ```
>
> Требования:
>
> 1. Cases упорядочены и детерминированы.
> 2. Case matcher получает typed input и возвращает typed action/reason.
> 3. Поддержать terminal actions: caller-owned `recover`, `suppress`, `delete`, `retry`, `error` и другие без enum в ядре.
> 4. `NoMatch` должен быть явным typed result, а не panic, zero-value ambiguity или `error`.
> 5. Ошибка matcher/policy прерывает выполнение как системный сбой.
> 6. Decision table должен уметь работать как обычный route handler или matcher для `RouteTable`.
> 7. Добавить тесты на order precedence, no-match, terminal action, matcher error и typed reason propagation.
>
> ### 3.4. Mutable route registry
>
> Добавить runtime registry для сценариев, где маршруты регистрируются после создания dispatcher:
>
> ```go
> type RouteRegistry[Req any, Kind comparable, Reason comparable, Payload any] interface {
>     Register(RouteSpec[Req, Kind, Reason, Payload]) error
>     Unregister(RouteID) error
>     Snapshot() RouteTableSnapshot[Req, Kind, Reason, Payload]
> }
> ```
>
> Точные имена можно изменить при реализации.
>
> Требования:
>
> 1. Registry должен быть generic и не должен знать о конкретных командах, callback formats или transport types.
> 2. Поддержать exact и prefix key specs через существующие keyed routing primitives.
> 3. Prefix groups должны иметь deterministic ordering и поддерживать `LongestPrefixWins`.
> 4. Rebuild/invalidation должны быть атомарными: concurrent dispatch не должен видеть частично собранную table.
> 5. Route IDs нормализуются и валидируются в одном месте.
> 6. Registry snapshot должен быть immutable для dispatch.
> 7. Ошибки duplicate route, invalid route id, conflicting prefix policy и invalid matcher должны быть typed или sentinel errors с тестами.
>
> ## 4. Что не входит в задачу
>
> 1. Не добавлять transport-specific packages или adapters.
> 2. Не добавлять зависимости в корневой модуль.
> 3. Не описывать в документации конкретные хост-приложения, соседние библиотеки, внешние сервисы или их модели данных.
> 4. Не добавлять встроенные terminal actions вроде `recover` или `suppress` в ядро: это caller-owned enum.
> 5. Не сохранять старые публичные интерфейсы только ради обратной совместимости.
> 6. Не дублировать уже реализованные `RouteResult`, `RouteMatch`, `OutcomeSink`, keyed routing, decision routes и `Chain`; новые primitives должны строиться поверх них.

## Критерии готовности

> ## 5. Критерии приемки
>
> 1. Есть `OutcomeProjector` или эквивалентный контракт, который принимает canonical `RouteResult` и возвращает caller-owned projection.
> 2. Есть `ErrorPolicy` или эквивалентный контракт для typed mapping dispatch/projection/system errors без строковых reason codes как обязательной модели.
> 3. Есть route binding/snapshot API, позволяющий вернуть typed branch/binding из routing layer без мутации внешнего state object.
> 4. Snapshot содержит route metadata и caller-supplied freshness/revision данные, достаточные для stale validation.
> 5. Есть `DecisionTable` / FSM primitive с ordered cases, explicit no-match, terminal actions и typed reasons.
> 6. Decision table можно использовать в обычном route handler или route table flow.
> 7. Есть mutable registry с atomic immutable snapshots для dispatch.
> 8. Registry поддерживает exact routes, prefix routes и deterministic `LongestPrefixWins`.
> 9. Concurrent tests подтверждают, что dispatch не видит частично обновленную registry table.
> 10. В тестах используются caller-owned enum types для kind, reason, action и branch.
> 11. Документация и examples остаются generic: без названий внешних продуктов, соседних библиотек, конкретных transport packages и версий.
> 12. Все тесты оформлены по AAA.
> 13. Перед релизом проходят:
>     - `make lint`
>     - `make test`
>
> ## 6. Релиз
>
> Изменение существенное и расширяет публичный контракт routing layer. Релиз выполнять через:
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
> В комментарии при закрытии авторам issue нужно указать, что теперь нужно изменить в своем коде:
>
> 1. заменить локальные projection helpers на `OutcomeProjector` и typed `ErrorPolicy`;
> 2. убрать ручное преобразование routing errors в terminal outcomes рядом с dispatch;
> 3. переносить route branch, binding payloads и snapshot в typed route binding, а не мутировать внешний state object;
> 4. заменить повторяющиеся `switch`-таблицы recovery/preflight flows на `DecisionTable` или FSM primitive с caller-owned actions;
> 5. заменить mutable side registry на `RouteRegistry` с atomic snapshots;
> 6. оставить domain classification, payload interpretation и transport-specific mapping на своей стороне, передавая в `routery` только generic typed contracts.

## Заметки

[Связанная ревизия c8de26a](https://github.com/skosovsky/routery/commit/c8de26ae53777571fdc91b177d7f172c982ae00a). Историческое задание из `.cursor/docs/task7.md`. [Правила переноса](../history/task-sources/index.md).
