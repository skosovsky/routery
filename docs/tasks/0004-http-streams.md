---
id: 0004
title: "Адаптация библиотеки `routery` для работы с HTTP-стримами"
status: done
priority: medium
created: 2026-12-22
---

# Техническое задание: Адаптация библиотеки `routery` для работы с HTTP-стримами

## Зачем

> ## 1. Контекст и проблематика
>
> Библиотека `routery` предоставляет мощный абстрактный механизм ретраев и таймаутов через универсальные дженерики (`Executor[Req, Res]`). Однако при работе со стандартной библиотекой `net/http` возникают две критические архитектурные проблемы:
>
> 1. **R1 (Истощение Body при ретраях):** Если HTTP-запрос создается с `Body`, но без `GetBody` (например, при передаче кастомного `io.Reader`), функция `cloneForAttempt` копирует указатель на оригинальный `Body`. При первой попытке тело вычитывается, и на последующие ретраи уходит пустой payload, что приводит к ошибкам вида `ContentLength=... with Body length 0`.
> 2. **R2 (Досрочная отмена контекста):** Универсальный `routery.Timeout` использует `defer cancel()` сразу после возврата результата из `Executor`. Для HTTP возврат `*http.Response` означает лишь получение заголовков. Попытка прочитать `resp.Body` на уровне приложения завершается ошибкой `context canceled`.

## Что сделать

> ## 2. Цели
>
> * Обеспечить безопасные ретраи любых HTTP-запросов, включая те, у которых не задан `GetBody`.
> * Реализовать HTTP-специфичный механизм таймаутов, который привязывает жизненный цикл контекста к чтению `Response.Body`, а не к получению заголовков.
> * Сохранить абстрактность ядра `routery`, реализовав изменения исключительно в пакете расширения `ext/http`.
>
> ---
>
> ## 3. Требования к реализации
>
> ### Задача 1: Безопасное клонирование `http.Request` (Исправление R1)
>
> **Файл:** `routery/ext/http/executor.go`
> **Функция:** `cloneForAttempt`
>
> **Логика работы:**
>
> 1. Если `request.Body == nil` или равен `http.NoBody`, возвращаем клон как есть.
> 2. Если `request.GetBody != nil`, используем стандартный механизм (вызываем `GetBody()` и присваиваем клону).
> 3. **Новое поведение:** Если `request.Body != nil`, но `request.GetBody == nil`:
> * Вычитать всё тело в память (`buf, err := io.ReadAll(request.Body)`).
> * Обязательно закрыть оригинальный `request.Body`.
> * Восстановить оригинальный запрос: `request.Body = io.NopCloser(bytes.NewReader(buf))` и определить для него `request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(buf)), nil }`.
> * Назначить клону тело из этого же буфера.
>
>
>
> ### Задача 2: Реализация `routeryhttp.Timeout` (Исправление R2)
>
> **Файл:** `routery/ext/http/middleware.go` (создать новый)
> **Сигнатура:** `func Timeout(timeout time.Duration) routery.Middleware[*stdhttp.Request, *stdhttp.Response]`
>
> **Логика работы:**
>
> 1. Создать таймаут-контекст: `timedCtx, cancel := context.WithTimeout(ctx, timeout)`.
> 2. Вызвать следующий исполнитель: `resp, err := next.Execute(timedCtx, req)`.
> 3. **Без defer cancel()!**
> 4. Если `err != nil` (ошибка на этапе сети) — вызываем `cancel()` немедленно.
> 5. Если `resp` успешен и содержит `resp.Body` (не равен `nil` или `http.NoBody`):
> * Обернуть `resp.Body` в кастомную структуру `cancelTimerBody`.
> * Привязать вызов `cancel()` к методу `Close()` этой структуры.
>
>
> 6. Если `resp` успешен, но тела нет (например, статус 204) — вызываем `cancel()` немедленно.
>
> **Структура обертки:**
>
> ```go
> type cancelTimerBody struct {
> 	io.ReadCloser
> 	cancel context.CancelFunc
> }
>
> func (b *cancelTimerBody) Close() error {
> 	defer b.cancel()
> 	return b.ReadCloser.Close()
> }
>
> ```
>
> ---

## Критерии готовности

> ## 4. Требования к тестированию
>
> В файле `routery/ext/http/executor_test.go` (или `middleware_test.go`) необходимо добавить два теста:
>
> 1. **TestCloneForAttempt_NoGetBody:**
> * Создать HTTP POST запрос с телом через `strings.NewReader` (без явного `GetBody`).
> * Вызвать `cloneForAttempt` дважды.
> * Убедиться, что оба клона позволяют вычитать тело полностью и оно совпадает с оригиналом.
>
>
> 2. **TestHTTPTimeout_BodyNotCanceled:**
> * Использовать `httptest.NewServer`, который отдает заголовки, делает `time.Sleep` на 100мс, а затем отдает тело.
> * Настроить `routeryhttp.Timeout` на 1 секунду.
> * Убедиться, что вызов `Execute` возвращает ответ, и последующее чтение `io.ReadAll(resp.Body)` проходит успешно без ошибки `context canceled`.
> * Проверить, что после вызова `resp.Body.Close()` контекст действительно отменяется.

## Заметки

[Связанная ревизия 810f136](https://github.com/skosovsky/routery/commit/810f136afc3bb487691115e3a19ee19a991a7b49). Историческое задание из `.cursor/docs/task3.md`. [Правила переноса](../history/task-sources/index.md).
