# Benchmarks e carga de workflows PostgreSQL

Este guia descreve como repetir os benchmarks do Engine e medir throughput da fila PostgreSQL. As medições servem para comparar revisões no mesmo ambiente; não são metas de desempenho nem comparações completas entre frameworks.

## Comparação Go, Python e TypeScript

O script executa cenários determinísticos sem chamadas de rede ou inferência: o loop sem tools e uma execução com quatro tools paralelas. As referências Python e TypeScript reproduzem apenas o loop mínimo e os mesmos payloads; elas não incluem validação, traces, checkpoints ou custos de subprocesso do Engine.

Requisitos: Go conforme `go.mod`, Python 3 e Node.js 22 ou mais recente.

```sh
python3 scripts/compare-agent-benchmarks.py --iterations 10000 --warmup 1000
```

`--iterations` define o número medido por cenário em cada linguagem. `--warmup` define quantas execuções de aquecimento fazer antes da medição. Use os mesmos valores e a mesma máquina ao comparar mudanças; evite executar outros trabalhos intensivos em paralelo.

## Carga PostgreSQL concorrente

O teste `TestPostgresWorkersDrainQueueConcurrently` verifica que 16 workers drenam 512 workflows sem duplicar claims. `BenchmarkPostgresWorkflowConcurrentWorkers` usa oito workers e informa workflows por segundo. Cada execução cria um schema de teste aleatório e o remove ao terminar. A URL precisa apontar para um banco dedicado a testes, e o usuário precisa poder criar e remover schemas.

Defina `TEL_TEST_DATABASE_URL` e rode uma carga fixa. A quantidade maior aumenta o tempo de execução sem depender da calibração automática do benchmark:

```sh
export TEL_TEST_DATABASE_URL='postgres://tel:senha@localhost:5432/tel_test?sslmode=disable'
go test -run '^$' \
  -bench '^BenchmarkPostgresWorkflowConcurrentWorkers$' \
  -benchtime=30000x -count=1 -timeout=20m ./core
```

Reduza `30000x` para uma verificação rápida ou aumente o valor para sustentar a fila por mais tempo. A duração varia conforme CPU, armazenamento, rede e configuração do PostgreSQL. O CI usa 2.000 workflows como verificação curta; isso não substitui um soak test de várias horas ou dias.

Para a medição refletir o servidor, execute os comandos no próprio host ou em uma máquina próxima ao PostgreSQL, com a mesma versão do código e configurações registradas. Por SSH, entre com uma chave já autorizada, faça checkout da revisão a medir, configure `TEL_TEST_DATABASE_URL` no shell remoto e rode o comando acima. Use banco isolado, nunca produção; não grave credenciais no repositório nem compartilhe a saída do comando com segredos.

Registre junto do resultado o commit, versões de Go e PostgreSQL, número de workers, quantidade de workflows, CPU/memória do host, armazenamento e localização relativa do cliente e do banco. Para comparar duas revisões, mantenha esses fatores iguais e repita a medição.

## Amostras deste workspace

As medições abaixo são históricas e específicas do host local Intel i7-6820HQ, não resultados esperados em outros ambientes:

- 20.000 iterações: Go 6,19 µs/op, Python 1,14 µs/op e TypeScript 0,10 µs/op sem tools; com quatro tools paralelas, 34,94, 121,72 e 6,66 µs/op.
- PostgreSQL local: aproximadamente 243 workflows/s em uma execução de 3.000 workflows com oito workers.
- PostgreSQL local, execução de 2026-12-06: 30.000 workflows concluídos em 103,9 s, cerca de 289,3 workflows/s com oito workers, usando pgvector/pgvector:pg16 (pgvector 0.8.6) em Docker e cliente no host Intel i7-6820HQ.
- PostgreSQL local, execução de 2026-12-06: 100.000 workflows concluídos em 369,5 s, cerca de 270,9 workflows/s com oito workers, no mesmo host e imagem de banco.

O número de workflows por segundo depende fortemente do PostgreSQL e do hardware. A execução de 100.000 workflows levou cerca de 6 minutos e 10 segundos e não apresentou falhas. Essa medição local não exercitou interrupções prolongadas nem failover de infraestrutura. A comparação de linguagens mede referências mínimas; não deve ser interpretada como paridade funcional ou comparação de frameworks completos.
