# Proposta: o berimbau simples como o ai-memory

Status: aprovada pelo dono em 2026-12-09, nada implementado. Escrita em 2026-12-07, a partir da direção do dono no mesmo dia;
atualizada em 2026-12-09. Os cards seguem a ordem abaixo.

É também o degrau 7 da escada (agentes rodando a noite toda sem ninguém): hoje o board só roda enquanto
um `tick --watch` subido à mão estiver vivo, e um reboot à noite para tudo até de manhã. O serviço
(seção 2) é o que tira esse limite.

## Objetivo

Quem usa o berimbau não precisa conhecer o fluxo nem ter uma IA orquestrando. A pessoa escreve o card
nas palavras dela, e o berimbau refina, desenha a solução e segue sozinho, parando só nos portões.
Para isso, o produto muda de forma em quatro pontos:

1. **Um serviço por máquina** atende todos os boards, com uma capacidade só.
2. **Poucos comandos:** `init`, `add`, `ok`, `back`, e `berimbau` sem argumentos abre o painel.
3. **Um painel** com todos os boards, e o widget do tclock como resumo.
4. **Uma versão instalada:** os boards rodam o berimbau de `~/.local/bin`, e `berimbau upgrade` troca
   a versão. O desenvolvimento do berimbau fica nas worktrees dos cards.

## Como é hoje (o que dói)

Medido nesta máquina em 2026-12-07:

- **Dois processos soltos.** Há um `tick --watch --forever` para o berimbau e outro para o webshop,
  subidos à mão com `setsid nohup`. Nenhum dos dois volta depois de um reboot.
- **Binários misturados.** O tick do berimbau roda `~/.local/bin/berimbau`. O do webshop roda
  `/tmp/claude-1000/s/045816238652/scratchpad/step6/bin/berimbau`, um binário de teste no scratchpad
  de uma sessão antiga. É exatamente a mistura que o modo instalado deve impedir.
- **Uma config por board.** `berimbau.toml` (wip 1) e `webshop.toml` (wip 2) repetem a identidade e a
  máquina. Sem o `BERIMBAU_CONFIG` certo, tudo falha com "identity is not set".
- **A capacidade não é da máquina.** O `wip` é somado por checkout (`SlotsTaken`, `tick.go:329`).
  Com os dois boards, a máquina roda até 3 unidades, e nenhum dos dois sabe do outro. A proposta de
  capacidade já dizia "cada máquina sabe quanto espaço tem"; o código ainda não faz isso.
- **Comandos que tropeçam:** `reject` só funciona num portão, falho ou pronto
  (`gate.go:53`, `state.go:577`). `move` apaga o feedback ao entrar na etapa (`state.go:304`), então o
  motivo não chega ao agente. Na prática, trocar o pedido de um card em andamento virou cancel + new.
  Todo card precisa de `take`.
- **Já resolvido desde 2026-12-07:** depois de `update --yes`, os cards abertos seguem no fluxo novo
  sem `take` (#43, PR #53), e o tick do berimbau roda um binário da main instalado à mão em
  2026-12-08. Falta o `upgrade`, então trocar a versão ainda é build, cópia e reinício pelo pid.
- **Dois registros de projetos.** O widget lê `~/.config/berimbau/tclock.toml`, e o berimbau não tem
  registro nenhum.

O que já ajuda:

- Só o `tick` lança runs. Nenhum comando lança (`tick.go:340`), então quem roda o tick é o único dono
  da capacidade.
- O engine já é um objeto por raiz (`open()`, `cli.go:599`). Vários boards num processo não exigem
  estado global novo.
- As runs sobrevivem ao fim do tick (`supervise.go:33`). O próximo tick as adota pelo `proc.json`.
  Trocar o binário ou reiniciar o serviço não mata o trabalho em andamento.
- O `min_engine` e o hold `engine_too_old` já existem (`board.go:369`, `hold.go:78`).

## Duas formas comparadas

| | A: daemon dono do estado | B: serviço que só move os boards (escolhida) |
|---|---|---|
| O processo | `berimbau serve` mantém o estado em memória e expõe um socket. CLI, painel e widget são clientes | `berimbau serve` é o `tick --watch` de hoje percorrendo todos os boards registrados |
| Onde fica o estado | no daemon, com cópia nos stores | onde já está: eventos no store, runs em `.berimbau/runs/` |
| Comandos | falam com o daemon; sem ele, ou não funcionam ou têm um segundo caminho direto | gravam o evento direto no store, como hoje, e acordam o serviço |
| Capacidade da máquina | o daemon soma | o serviço soma, sob uma trava da máquina; um `tick` manual pega a mesma trava |
| Código novo | protocolo, versão do protocolo, reconexão, ciclo de vida do socket | registro, um laço sobre os boards, a trava da máquina |
| Quem precisa saber o quê | todo cliente precisa saber falar com o daemon | ninguém: os comandos não mudam de natureza |

**Escolha: B.** Cada estado continua com um dono só: os eventos no store, as runs na máquina e a
capacidade no processo que lança. Cada tarefa tem um caminho só: um comando grava o evento, e quem
lança é sempre o tick. A forma A cria uma segunda cópia do estado e dois caminhos para cada comando.

## A forma escolhida

### 1. Uma config por máquina e um registro de boards

```toml
# ~/.config/berimbau/config.toml   (uma por máquina; BERIMBAU_CONFIG continua valendo para testes)
identity = "github:gmbarragam"   # opcional: sem ela, vem de `gh api user` e fica gravada aqui
machine  = "laptop"
wip      = 3                     # capacidade da MÁQUINA, em unidades de peso, somada em todos os boards
auto_take = true
```

```toml
# ~/.config/berimbau/boards.toml   (escrito pelo init; o dono raramente edita)
[[board]]
path = "/home/me/Documents/berimbau"
max_wip = 1            # opcional: teto deste board dentro da capacidade da máquina

[[board]]
path = "/home/me/Documents/webshop"
```

- O **board é achado pela pasta**, como já é (`findProject`).
- A **store padrão** continua sendo `.berimbau/store`, relativa a cada projeto. Uma store ai-memory
  continua possível, por board, em `[board.store]`.
- **Identidade:** se a config não tem `identity`, o berimbau roda `gh api user --jq .login` uma vez e
  grava o resultado. Sem `gh`, o erro diz exatamente a linha a acrescentar.
- O `tclock.toml` deixa de listar projetos: o widget lê o registro.

### 2. O serviço

```
berimbau service install     # escreve e liga a unidade systemd de usuário (launchd no macOS)
berimbau service uninstall
berimbau service status      # ligado? qual versão? quando foi o último tick de cada board?
```

- A unidade roda `~/.local/bin/berimbau serve`, sempre o binário instalado, com `Restart=on-failure`.
  O modelo é o de `ai-memory setup`, que já funciona nesta máquina.
- `serve` percorre os boards do registro, um tick em cada, e depois dorme. É o `watchLoop` de hoje
  com uma lista de raízes no lugar de uma.
- **Capacidade da máquina:** antes de lançar num board, o tick soma o peso que já roda nos outros
  boards registrados (lido dos `runs/` de cada um, sem estado novo) e usa
  `wip - usado nos outros`, limitado pelo `max_wip` do board. A soma e o lançamento acontecem sob
  `~/.local/state/berimbau/launch.lock`. Um `berimbau tick` manual pega a mesma trava, então dois
  processos nunca estouram a máquina juntos.
- A reserva por idade e o auto-take continuam valendo, agora contra a capacidade da máquina.
- **Acordar:** cada comando que grava um evento toca `~/.local/state/berimbau/wake`. O serviço
  acorda na hora, sem esperar o próximo intervalo.
- O board que falha (store fora, flow desatualizado) aparece no `service status` e no painel, e não
  para os outros.
- Sem o serviço, `berimbau tick` dentro de um board continua funcionando, para testes e para quem não
  quer serviço.

### 3. Os comandos

| Comando | O que faz | Substitui |
|---|---|---|
| `berimbau init` | escreve `.berimbau/` (os dois modelos do PR #33), registra o board e oferece `service install` | `init` + `tick --watch` à mão |
| `berimbau add "<nas minhas palavras>"` | cria o card e já o assume nesta máquina. O título é a primeira linha; o planner refina o resto | `new --take` |
| `berimbau ok [card]` | aprova o portão ou responde à pergunta do agente | `approve` |
| `berimbau back [card] "<motivo>" [--to <etapa>]` | em **qualquer** estado aberto: para a run se houver, e o card volta para a etapa (a atual, por padrão) com o motivo como feedback do agente | `reject`, `move` com motivo, cancel + new |
| `berimbau` | abre o painel; fora de um terminal, imprime o status de todos os boards | `status`, `inbox -i` |
| `berimbau upgrade` | troca o binário instalado (ver a seção 5) | — |

- **O card é opcional** em `ok` e `back` quando só um card do board espera por você. Com mais de um,
  o comando lista quais e pede o id.
- **`back` em qualquer estado** é a única mudança no engine que não é só de CLI. O `rejected` passa a
  valer também em `running`, `idle` e `interrupted`. O engine sinaliza a run como já faz no `move`
  (`engine.go:302`), e o fold entra na etapa **mantendo** o feedback. Isso quebra a regra atual do
  fold (`state.go:577`), e cards antigos continuam lendo igual porque nenhum evento antigo muda de
  sentido.
- `take`, `approve`, `reject`, `move` e `new` ficam por uma versão como apelidos escondidos, avisando o
  nome novo, e depois saem.
- `status`, `card`, `report`, `stop`, `cancel`, `assign`, `update` e `doctor` continuam, sem mudança.
  Ganham `--all` onde faz sentido.

### 4. O painel e o widget

- `berimbau` sem argumentos abre o painel: todos os boards do registro, os cards de cada um, e no
  topo o que espera por você. Teclas: `o` ok, `b` back (abre o editor de motivo), `a` add, `enter`
  detalhe do card, `p` abre o PR, `q` sai.
- O painel reaproveita o `inbox -i` (`internal/cli/inbox.go`): a decodificação de teclas, o editor de
  motivo, a confirmação, a checagem de card mudado antes de gravar e a busca do PR. A mudança é o
  callback `open` passar a receber o board.
- O widget do tclock continua o mesmo (`kit/tclock`). Ele passa a ler `berimbau status --all --json`
  e `inbox --all --json`, e o popup abre o painel.
- O JSON de `status` e `inbox` ganha um campo `v` (versão do formato), porque agora o widget depende
  dele em contrato.

### 5. Versão instalada e upgrade

- O binário passa a saber sua versão: `berimbau version` imprime a versão e o commit, gravados no
  build com `-ldflags`. O `Version` gravado em cada evento passa a ser essa versão.
- `berimbau upgrade [--from <checkout>]` compila a partir de um checkout do berimbau (por padrão o
  registrado na primeira instalação), na main atualizada. Ele verifica o novo binário com
  `version` e um `doctor` em cada board, troca `~/.local/bin/berimbau` com um rename atômico e
  reinicia o serviço.
- As runs em andamento não sentem a troca. Elas já são processos próprios (`__run`), e o Linux mantém
  o binário antigo aberto até elas terminarem. As novas runs usam o novo.
- Um board com `min_engine` acima da versão instalada continua parado em `engine_too_old`. O painel
  diz "rode `berimbau upgrade`".
- **Desenvolver o berimbau com o berimbau:** os cards do berimbau compilam e testam o binário da sua
  worktree. O serviço nunca roda esse binário. Depois do merge de um card, `berimbau upgrade` põe a
  mudança em uso.

## O que muda para os dois boards desta máquina

1. Uma config só, com `wip = 3`, e `max_wip = 1` no berimbau, para manter o comportamento de hoje.
2. `boards.toml` com berimbau e webshop.
3. `berimbau service install`. Os dois ticks soltos saem: eles são parados pelo pid, depois que o
   serviço estiver de pé.
4. `berimbau.toml` e `webshop.toml` saem; `tclock.toml` perde a lista de projetos.

## Ordem dos cards, se aprovado

Cada card com teste, mutação e o binário real, como os anteriores. O primeiro vem primeiro porque os
outros dependem do modo instalado para não misturar binários.

1. **Versão e upgrade:** `berimbau version`, ldflags, `upgrade --from`.
2. **Registro e config por máquina:** `boards.toml`, `init` registra, identidade do `gh`,
   `status --all` e `inbox --all` com `v`, o widget lê o registro.
3. **`serve` e `service install`:** um processo para todos os boards, capacidade da máquina sob
   `launch.lock`, o arquivo `wake`.
4. **`add`, `ok` e `back`:** inclui a mudança no fold do `rejected`.
5. **O painel:** `berimbau` sem argumentos, a partir do `inbox -i`.
6. **Migração desta máquina e fim dos apelidos:** feita por mim com o dono, fora dos cards, porque
   mexe em processos vivos e em configs pessoais.

## Opções descartadas

1. **Daemon dono do estado (forma A).** Ver a tabela acima.
2. **Um serviço por board (`service install` em cada projeto).** É o problema de hoje com outro
   nome: N processos que não sabem da capacidade uns dos outros.
3. **Container para o serviço.** O berimbau precisa do git, do `gh` e do login do Claude do host.
   Isolar os agentes em container continua uma ideia separada, para depois.
4. **Upgrade por releases no GitHub.** Hoje há um usuário, e ele tem o código. Um checkout local
   basta. Releases podem vir quando houver outro usuário.
5. **Nomes em português (`volta`).** Todo nome do produto é inglês (`CLAUDE.md`, `TestVocabularyListsEveryName`), então o `volta` pedido pelo dono vira `back`.

## Decidido pelo dono em 2026-12-09

- **Forma B** aprovada: um serviço que só move os boards; o estado continua nos stores.
- **Capacidade da máquina:** `wip = 3`, com `max_wip = 1` no berimbau.
- **`back` num card rodando:** volta para a mesma etapa, e o agente recomeça com o motivo.
- **Upgrade:** não respondido; segue o proposto (checkout local na main) até o dono dizer outra coisa.
