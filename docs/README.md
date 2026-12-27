# Documentation

Start with the runnable [core quickstart](../README.md) and [root examples](../example_test.go).

| Guide | Public contract |
| --- | --- |
| [Dependency profiles](cloud-readiness.md) | MongoDB sessions, S3 attempts and Prompty versions |
| [Verification](verification.md) | Make gates, profiles and prerequisites |
| [Release](release/runbook.md) | Source/candidate publication and recovery |
| [Routing and health](routing-contracts.md) | Deterministic tables, fingerprints, validation, breaker health |
| [Execution and ownership](execution-contracts.md) | Canonical partial facts, lifetimes, retry, physical attempts, Sequence/Race |
| [Adapter replay](adapter-replay-contracts.md) | SDK retries and transport-specific ownership/replay evidence |
| [API choices](api-choices.md) | Current entry points and selection criteria |
| [Migration](migration.md) | Versioned changes and caller actions |
| [Conformance](conformance-contracts.md) | Host/backend requirements and test doubles |
| [Installed consumers](evidence/task15/README.md) | Published v0.7.3 and local v0.8.0 candidate |

Historical implementation diaries and reviews live under [history](history/).
Task8–12 history is retained as evidence from its original implementation, not the current API reference.

Commands recorded in [historical task13 acceptance](task13-acceptance.md), audits and closeout describe their original runs.
Use [verification](verification.md) and the [release runbook](release/runbook.md) for current tooling.

## Работа в репозитории

- [Карта модулей и путь запроса](architecture.md), [инструкции для агентов](../AGENTS.md).
- Решения — [границы модулей](decisions/0001-module-boundaries.md) и [владение потоком](decisions/0002-stream-ownership.md). Для нового ADR укажи контекст, решение и последствия.
- [Задачи](tasks/) и [соответствие старым номерам](history/task-sources/index.md). Старые спецификации и исходные чекбоксы внутри цитат сохранены для истории. Текущий статус задаёт заголовок карточки.
- [Эксперименты с отправкой](dispatch-experiments.md) и [материалы выпуска v0.8.0](releases/v0.8.0/NOTICE.md).

- [Аудит среды и настройки облака](ai-native-audit.md)

### Новая задача

Один файл в `docs/tasks/NNNN-latin-slug.md`. Выбери следующий свободный номер. Сохраняй ведущие нули в ID. В created укажи дату создания карточки. Укажи priority из high, medium, low и status из todo, in-progress, blocked, done. Для blocked опиши препятствие и условие продолжения. При завершении добавь в заметки ссылку на коммит реализации и результаты проверок.

```markdown
---
id: 0035
title: "Уточнить пример маршрутизации"
status: todo
priority: medium
created: 2026-12-22
---

## Зачем
Какую проблему испытывает пользователь?

## Что сделать
Какие файлы, контракты и ограничения затронуты?

## Критерии готовности
Какая команда проверяет наблюдаемый результат?

## Заметки
Решения, ссылки, результаты и ограничения.
```
