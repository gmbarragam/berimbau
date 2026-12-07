# Proposta: capacidade por peso, backfill e auto-take

Status: peso e capacidade (decisão 1), reserva por idade (decisão 2) e auto-take (decisão 3, passo 4)
implementados. Escrita em 2026-12-07. A trilha de decisões está em `.audit/capacity-and-auto-take.tsv`.

## Objetivo

Deixar cada máquina rodar tanto trabalho quanto cabe nela, sem que um card pesado fique esperando
para sempre, e, para quem quiser, sem precisar dar `take` em cada card. A ideia vem do escalonador
que o ThePrimeagen descreve em "The Joy of coding is Gone" (4:00 a 5:10): cada job tem um custo,
cada máquina sabe quanto espaço tem e puxa da fila global quando tem espaço. No berimbau a fila
global já existe (o board no store) e o puxar também (o `tick` de cada máquina). Faltam três coisas:

1. **Capacidade por peso.** Hoje `wip = 2` conta cards. Um card que só conversa com o agente e um
   card que roda build e testes pesados contam igual.
2. **Backfill sem fome.** Quando o próximo card não cabe, um menor que caiba deve rodar, mas o
   grande não pode ficar para trás para sempre.
3. **Auto-take opcional.** A máquina pega sozinha cards livres do board quando tem espaço.

## Como funciona hoje (o que a proposta muda)

- `idle` (linha 14 de `decide.go`) só inicia um check ou lança um agente se `SlotsTaken < WIP`.
  `SlotsTaken` conta os cards que ocupam uma vaga desta checkout à frente deste: os que estão rodando
  e os que estão em check antes do agente (entre esses, o mais antigo passa primeiro). Um check que
  respondeu 75 solta a vaga. Resultados prontos são gravados com qualquer WIP.
- O `tick` percorre os cards em ordem de id, que é a ordem de criação (`LoadAll` ordena por id).
  Isso já é uma fila FIFO.
- Como todo card pesa 1, ninguém fica preso atrás de ninguém: se não há espaço para um, não há
  para nenhum. **O peso cria os dois problemas de uma vez:** backfill passa a ser possível, e a
  fome do card grande passa a ser um risco.
- Um card só roda numa checkout que deu `take` (consentimento, design §13.4). A trava que decide
  quem lança de fato é o claim em `claims/<slot>.md`, criado com `create_only`.

## Decisão 1: peso por etapa, capacidade em unidades

Duas formas foram comparadas (skill architect):

| | A: recursos (CPU, memória) | B: um número só (peso) |
|---|---|---|
| Board | `cost = { cpu = 4, mem = "4G" }` por etapa | `weight = 3` por etapa |
| Máquina | `capacity = { cpu = 8, mem = "16G" }` | `wip = 6` passa a ser capacidade em unidades |
| Fiel ao custo real | mais | menos: o peso é uma estimativa |
| Quem precisa saber o quê | quem escreve o board precisa medir CPU e memória | só "essa etapa é leve ou pesada" |
| Compatível com hoje | não: muda o significado de `wip` | sim: peso padrão 1 dá exatamente o comportamento atual |

**Escolha: B.** Com um notebook e poucas etapas, "leve ou pesado" é a informação que existe de
verdade. Ninguém mede quantos GB a etapa de review gasta. B não muda nada para quem não configura
peso, e A pode vir depois sem quebrar B (um `weight` vira atalho de um recurso).

Formato:

```toml
# .berimbau/board.toml
[defaults]
weight = 1            # padrão; omitido = 1

[[step]]
id = "build"
weight = 3            # roda o agente, vite build e os testes

[[step]]
id = "review"
weight = 1            # só o agente lendo o diff
```

```toml
# config.toml desta máquina
wip = 4               # agora em unidades de peso; 4 = um build e um review juntos
```

- `weight` entra nos limites que já herdam de `[defaults]` (como `timeout`), então cada etapa pode
  ter o seu.
- Um card ocupa o peso **da etapa em que está** enquanto tem algo rodando nesta checkout (agente ou
  check).
- A linha 14 vira `WeightTaken + weight(etapa) > WIP → Nothing`, onde `WeightTaken` soma o peso dos
  cards que `SlotsTaken` conta hoje (o card em check também ocupa o seu peso) e o portão continua
  valendo só para iniciar um check ou lançar um agente.
- **Card que nunca cabe:** etapa com `weight` maior que o `wip` desta máquina para com
  `awaiting_human`, motivo `too_heavy`, e detalhe "peso 6, esta máquina comporta 4". Sem isso o
  card esperaria para sempre e, com a regra da decisão 2, travaria a máquina inteira.
- `berimbau status` e o widget passam a mostrar `peso usado/wip`, por exemplo `3/4`.

## Decisão 2: backfill com reserva por idade

Com peso, o `tick` continua percorrendo os cards em ordem. Quem não cabe é pulado e o próximo é
tentado. **Isso já é backfill, sem código novo.** O risco é o oposto: cards leves chegando sem
parar e o pesado nunca encontrando espaço.

Três formas foram comparadas:

| | Regra | Problema |
|---|---|---|
| FIFO estrito | se o primeiro não cabe, ninguém lança | desperdiça a máquina, o problema que o Prime descreve |
| Backfill puro | quem couber, lança | o card pesado pode passar fome para sempre |
| Backfill de verdade (Slurm) | um leve só lança se não atrasar o início do pesado | precisa saber quanto tempo cada card leva, e isso não temos |
| **Reserva por idade** (escolhida) | backfill puro até o pesado esperar `reserve_after`; depois disso, nada novo lança à frente dele até ele caber | o pesado espera no máximo `reserve_after` mais o tempo de terminar o que já roda |

```toml
# config.toml
reserve_after = "10m"   # padrão; "0" = FIFO estrito; "off" = backfill puro
```

- "Esperando desde" fica num arquivo local, `.berimbau/runs/<card>/waiting-since`, e não num evento.
  A capacidade é de uma máquina, então a espera também é. Um evento por tick sujaria o board.
- A reserva só impede **novos** lançamentos. O que já roda continua até terminar.
- Só um card reserva por vez: o mais antigo que passou do prazo.
- Um card reservado aparece em `status` como `waiting for room (reserved since 10:42)`. O horário é o
  momento em que o prazo passou (`waiting-since + reserve_after`), não o começo da espera.
- Cards que já estão em check não são segurados: são trabalho em andamento e, parados, guardariam suas
  unidades para sempre e o reservado nunca caberia (deadlock).

## Decisão 3: auto-take opcional, ligado por padrão e sempre avisado

```toml
# config.toml
auto_take = true      # padrão nas configs novas criadas por `berimbau init`
```

O que pega:

- Só cards em `needs_take`: nenhuma checkout tem consentimento válido. **Auto-take nunca rouba** um
  card de outra máquina. O `take` manual move o card; o automático não.
- Só cards sem dono ou cujo dono é você (`EffectiveOwner` vazio ou igual à sua identidade). Um card
  atribuído a outra pessoa espera por ela.
- **Só quando cabe.** Pega um card só se o peso da etapa dele cabe agora (decisão 1). Sem isso uma
  máquina tomaria o board inteiro e as outras ficariam sem nada para puxar. É o "puxa quando tem
  espaço" do Prime.
- Nunca aprova gate, nunca responde `reject`, nunca tira um card de `held` ou `stopped`. Pegar não
  é decidir.

Como avisa (porque vem ligado):

1. **No `init`:** a config gerada traz `auto_take = true` com um comentário dizendo o que faz e como
   desligar, e o `init` imprime isso.
2. **A cada take automático:** o `tick` imprime
   `auto-take: took card 01… "Título" (auto_take = true in config.toml)`.
3. **No `new` sem `--take`:** "auto-take is on here: the next tick takes it".
4. **No histórico:** o evento `taken` ganha `auto: true`. `berimbau card` mostra
   "taken automatically by laptop".
5. **Custo:** cada card pego roda um agente e gasta tokens. A primeira vez que uma checkout pega
   sozinha, o aviso diz isso explicitamente, uma vez.

Duas máquinas pegando o mesmo card (a trava do projeto só cobre uma checkout), duas regras do fold
decidem (design §13.2):

- Um `taken` automático é ignorado se, no seu lugar no log, o card não está `idle`, há consentimento
  válido em outra checkout ou a visita mudou. Nunca passa por cima de um `take`, não tira de
  `stopped` e não toca em card parado num gate.
- **O consentimento automático segue o claim.** Os ids são ordenados pelo relógio de cada máquina, não
  por quem gravou primeiro. Quando um claim é aceito de outra checkout, o consentimento automático
  passa para ela, para o vencedor não travar em `taken_elsewhere` nos checks de saída. Um
  consentimento manual nunca se move assim.

O claim continua sendo `create_only` e só um ganha. **Isso precisava de uma prova antes da
implementação:** duas checkouts com `auto_take` no mesmo store ai-memory, um card livre, os dois
`tick` ao mesmo tempo, cem rodadas, sempre uma run só. Já provamos o equivalente no GitHub.
No ai-memory ainda não.

**Resultado (2026-12-07).** Nenhum lançamento duplo e nenhum `Create` não exclusivo.

- Provado no store de arquivos e no ai-memory 3.2.3 (servidor descartável do teste):
  `storetest` `ConcurrentCreate`, N = 2, 5 e 10 escritores no mesmo caminho novo, 100 rodadas cada.
  Sempre um `Create` com sucesso, o resto `ErrExists`, e o corpo gravado é o do vencedor.
- Provado só no store de arquivos: `TestTwoCheckoutsRaceToLaunch` (`kit/claude`), duas checkouts, 50
  rodadas soltando os dois claims juntos e 50 soltando um de cada vez. Sempre uma run e um processo
  de agente. Ali quem muda o consentimento é o `take`: A decide lançar, B pega o card e decide o
  mesmo, e os dois disputam o claim. Com `auto_take`, `TestTwoCheckoutsAutoTakeOneCard`
  (`internal/engine`) cobre a corrida no store de arquivos.
- Não provado: a corrida das duas checkouts no ai-memory e escritas ambíguas (um `Create` que grava
  mas devolve erro).

## O que muda para o webshop

```toml
# .berimbau/board.toml do webshop (sugestão)
[[step]]
id = "plan"       # agente lendo e escrevendo o plano
weight = 1
[[step]]
id = "build"      # agente + vite build + vitest
weight = 3
[[step]]
id = "pr"         # push e gh
weight = 1
[[step]]
id = "review"     # revisor e fixer, que também rodam os testes
weight = 2
[[step]]
id = "validate"   # só checks: testes de novo
weight = 2
```

Com `wip = 4`: um build e um plan juntos, ou dois reviews, mas nunca dois builds. Hoje o `wip = 2`
permite dois builds ao mesmo tempo. Foi com dois cards rodando que a carga da máquina chegou perto de
10 e os testes de tempo do berimbau ficaram instáveis (relação observada, não medida).

## Ordem de implementação (se aprovado)

1. **Prova do claim no ai-memory** (acima). Se falhar, conserta o claim primeiro; o resto depende dele.
   Feito: o claim não falhou. `ConcurrentCreate` passa no store de arquivos e no ai-memory 3.2.3;
   `TestTwoCheckoutsRaceToLaunch` passa no store de arquivos. Limites no "Resultado" acima.
2. Peso e capacidade, com o card `too_heavy`. Peso padrão 1 tem que dar o comportamento de hoje
   sem nenhum teste mudar.
   Feito (`docs/v1-engine-core.md` §7.2). Um card em check ocupa o peso da etapa, como já ocupava
   sua vaga.
3. Reserva por idade, com teste de fome: um card de peso 3, um fluxo constante de cards de peso 1,
   e a garantia de que o pesado lança dentro de `reserve_after`.
   Feito (`docs/v1-engine-core.md` §7.2, "Reservation"; `TestHeavyCardLaunchesAfterReserveAfter`).
4. Auto-take com os avisos e a marca `auto: true`.

Cada passo com teste, mutação e o binário real, como os anteriores.

## Opções descartadas

1. **Banco novo (SQLite local, PlanetScale global, como no vídeo).** O store ai-memory já é a fila
   global, e o estado local é pequeno e vem dos eventos. Ver a conversa de 2026-12-07.
2. **Medir memória livre na hora de lançar.** Parece preciso, mas o agente cresce depois de
   lançado, e a medida no instante do lançamento engana. Pode virar uma trava extra depois.
3. **Prioridade por card.** Ninguém pediu. A ordem de criação basta, e a reserva cobre a fome.
4. **Auto-take desligado por padrão.** Você pediu que pudesse vir ligado com aviso. Os cinco avisos
   acima existem para isso.

## Em aberto

- O nome `wip` com o sentido de "unidades de peso". Mantive para não quebrar configs. Um alias
  `capacity` pode vir junto.
- Peso por card (`berimbau new --weight 5` para um refactor grande). Fica para depois, se o peso
  por etapa não bastar.
- Um card pesado livre não é reservado: numa máquina ocupada, cards livres mais leves podem passar na
  frente dele indefinidamente.
- Um card cujo check responde 75 solta o seu espaço, então o auto-take pega mais cards.
- A corrida de duas checkouts com `auto_take` ainda não foi provada no ai-memory.
