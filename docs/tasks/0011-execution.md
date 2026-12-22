---
id: 0011
title: "Сделать авторизацию повторной попытки согласованной с late events и deadline"
status: done
priority: medium
created: 2026-12-22
---

# 09. Сделать авторизацию повторной попытки согласованной с late events и deadline

## Зачем

> Приоритет: P1. Статус: Done. Общие ограничения: [README](../history/task-sources/execution-review.md). Зависимостей нет.
>
> ## Проверенная основа
>
> - `policy/execution/sequence.go`, `Run`: `checkStart` выполняется перед `Boundary.Run`, куда передаётся исходный context.
> - Там же `advance`: после Wait выполняются Snapshot/Decide, затем пользовательский `Next`. После Next актуальные факты предыдущей попытки больше не участвуют в разрешении dispatch.
> - `policy/attempt/coordinator.go`: `Update`, `Snapshot` и `Begin` синхронизированы по отдельности; единого перехода разрешения повтора сейчас нет.
> - `policy/execution/boundary.go`: Fresh проверяется до/после admission, но между фазами проверяется `ctx.Err()`, а собственный `Sequence.Deadline` до Boundary не доходит.
> - `Receipt.Record` допускает поздние события и повторный settlement. У него отдельный mutex; проектирование должно учитывать порядок блокировок с Coordinator.
> - `sequence_safety_test.go`, `TestSequenceRechecksLateCommitBeforeRepeat` проверяет событие во время Wait, но не во время Next/следующего admission.

## Что сделать

> ## Проблема и воспроизведение
>
> 1. Первая попытка завершается transport error с Unknown. Host разрешает безопасное дублирование, но не reset опубликованного вывода. Во время Next приходит допустимый `Committed=true`. Сейчас стартует вторая попытка: два dispatch, итоговый `err=nil`.
> 2. `Now=100`, `Sequence.Deadline=101`; Admit сдвигает управляемые часы к 102 и разрешает вызов. Сейчас dispatch выполняется после deadline с `err=nil`.
>
> ## Требуемый контракт и реализация
>
> - Описать точный момент окончательной авторизации следующего dispatch. Событие, принятое до этой границы, обязано участвовать в replay decision; событие после границы остаётся наблюдаемым late event и не обещает удалённый rollback.
> - Граница должна учитывать Next, Fresh и admission. Проверка только после Wait или одна дополнительная несинхронизированная Snapshot после Next недостаточна.
> - Согласовать авторизацию с monotonic facts и бюджетом Coordinator. Не удерживать внутренние mutex на пользовательских callbacks, ожидании, сетевом dispatch или cleanup. Исключить deadlock между Receipt и Coordinator.
> - Определить freshness caller-owned Replay evidence: какие факты неизменны на переходе, какие перепроверяются перед разрешением. Не выводить разрешение side effects из bool transient-error.
> - Если разрешение отозвано после выделения identity/reservation, сохранить identity и consumed budget; гарантированно не запущенную попытку завершить как NotExecuted и выполнить settlement. Не превращать uncertain admission в доказанный release.
> - Эффективный deadline — наиболее ранний из context, Sequence и допустимого scheduling constraint; ни один callback не может его продлить. Проверять после потенциально долгих preflight/admission и непосредственно на границе разрешения dispatch.
> - Описать совместную семантику `Now` и context deadlines. Тестовые часы должны быть управляемыми; нельзя механически передать синтетическое время в wall-clock timer и получить ложный cancellation.
> - Deadline распространяется на исполнение через context; это cooperative cancellation, не гарантия остановки удалённой операции. Сохранить ownership живого результата: возврат Run сам по себе не должен преждевременно отменять stream, но наступление deadline продолжает действовать.
> - Сохранить typed Stop/Reconcile/Defer, Failure.Err, trace, контрольные ошибки без retry и settlement failure как запрет продолжения.
> - Реализовать в существующих `attempt`/`execution`, без второго retry engine, обязательного observer или storage. Удалить заменённые пути; синхронизировать публичную документацию и примеры.

## Критерии готовности

> ## Приёмка — AAA
>
> - [x] Late Committed во время Wait, Next, Fresh и Admit до границы авторизации: без ResetProtocol следующий внешний вызов не происходит; число admission/dispatch/settlement проверено явно.
> - [x] Те же фазы с явным reset и независимым доказательством safe replay: разрешённый повтор работает; один reset не разрешает дублирование эффекта.
> - [x] Конкурентные Record и авторизация проверены каналами для обоих порядков. После границы нет обещания rollback; late факт и settlement доступны.
> - [x] Истечение deadline во время initial/retry Fresh, Admit, Next и Wait блокирует новый dispatch; уже выделенная reservation корректно завершается.
> - [x] Context deadline нельзя расширить Sequence или Schedule; cancellation учитывается при нулевой задержке.
> - [x] Stream остаётся доступен после Run до Close/deadline; cleanup имеет отдельный ограниченный context, не теряет ошибку и выполняется один раз.
> - [x] Общий Coordinator не позволяет превысить бюджет при конкуренции; identity не переиспользуются. Запрет новой попытки не стирает предыдущий partial result/trace.
> - [x] Существующие Race acceptance/late-result, quota и ownership тесты проходят: изменения Coordinator не ухудшают соседние композиции.
>
> Проверки: `go test -race ./policy/attempt ./policy/execution ./policy/quota`, затем общие gates из README. Регрессионные тесты должны сначала воспроизводить оба дефекта на исходной реализации.
>
> ## Feature list
>
> ```json
> [
>   {"id":"09-replay","description":"Согласованная авторизация повторов относительно late facts и бюджета","passes":true,"notes":"Два независимых reviewer: полнота 100%, открытых подтверждённых дефектов нет; целевые race-тесты, make lint и make test прошли. Evidence: docs/task9-closeout.md."},
>   {"id":"09-deadline","description":"Deadline действует через preflight, admission, dispatch и lifetime","passes":true,"notes":"Два независимых reviewer: полнота 100%, открытых подтверждённых дефектов нет; целевые race-тесты, make lint и make test прошли. Evidence: docs/task9-closeout.md."},
>   {"id":"09-contract","description":"Контракты, adversarial tests и миграция обновлены без legacy путей","passes":true,"notes":"Два независимых reviewer: полнота 100%, открытых подтверждённых дефектов нет; целевые race-тесты, make lint и make test прошли. Evidence: docs/task9-closeout.md."}
> ]
> ```

## Заметки

[Связанная ревизия 225f010](https://github.com/skosovsky/routery/commit/225f010849f13e8299d4ee8544e5e3e1a9b43884). Историческое задание из `.cursor/task/task9-execution.md`. [Правила переноса](../history/task-sources/index.md).
