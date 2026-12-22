# integration/prompty

Следуй [общим правилам](../../AGENTS.md). Из корня запусти `make test MODULES=integration/prompty`.

Один Lifetime на вызов. Выбирай Events или синхронный Consume. В callback вызывай Cancel. Ожидай Close снаружи. Добавь make test-prompty-consumer.
