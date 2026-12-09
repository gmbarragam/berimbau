# Proposta: o berimbau simples como o ai-memory

Status: aprovada pelo dono em 2026-12-09. Os cards 1 a 3 foram entregues (versão e upgrade, registro e
config por máquina, `serve` e `service`); os cards 4 a 6 não foram construídos. Escrita em 2026-12-07,
a partir da direção do dono no mesmo dia; atualizada em 2026-12-09. Os cards seguem a ordem abaixo.

É também o degrau 7 da escada (agentes rodando a noite toda sem ninguém). O serviço (`serve` e
`service install`, Linux) já tira o limite do `tick --watch` subido à mão; o que falta é a forma de usar:
poucos comandos e o painel.

## Objetivo

Quem usa o berimbau não precisa conhecer o fluxo nem ter uma IA orquestrando. A pessoa escreve o card
nas palavras dela, e o berimbau refina, desenha a solução e segue sozinho, parando só nos portões.
O que ainda falta para isso:

1. **Poucos comandos:** `init`, `add`, `ok`, `back`, e `berimbau` sem argumentos abre o painel.
2. **Um painel** com todos os boards, e o widget do tclock como resumo.

Já entregue: um serviço por máquina para todos os boards, com uma capacidade só, e uma versão
instalada com `berimbau upgrade`.

## Como é hoje (o que ainda dói)

- **Uma config por board.** `berimbau.toml` (wip 1) e `webshop.toml` (wip 2) ainda repetem a identidade
  e a máquina nesta máquina; a config por máquina e o `boards.toml` existem, mas a migração (card 6)
  não foi feita.
- **Comandos que tropeçam:** `reject` só funciona num portão, falho ou pronto
  (`gate.go:53`, `state.go:577`). `move` apaga o feedback ao entrar na etapa (`state.go:304`), então o
  motivo não chega ao agente. Na prática, trocar o pedido de um card em andamento virou cancel + new.
  Todo card precisa de `take`.
- **O widget** do tclock ainda lê `~/.config/berimbau/tclock.toml`, e não o registro de boards.

O que já ajuda:

- Só o `tick` lança runs. Nenhum comando lança (`tick.go:340`), então quem roda o tick é o único dono
  da capacidade.
- As runs sobrevivem ao fim do tick (`supervise.go:33`). O próximo tick as adota pelo `proc.json`.
  Trocar o binário ou reiniciar o serviço não mata o trabalho em andamento.

## A forma escolhida

O serviço é a forma B: `berimbau serve` percorre os boards registrados, e os comandos gravam o evento
direto no store. Cada estado tem um dono só (eventos no store, runs na máquina, capacidade no processo
que lança) e cada tarefa tem um caminho só. A forma A (daemon dono do estado, com socket) foi
descartada.

### 3. Os comandos

| Comando | O que faz | Substitui |
|---|---|---|
| `berimbau init` | escreve `.berimbau/` (os dois modelos do PR #33), registra o board e oferece `service install` | `init` + `tick --watch` à mão |
| `berimbau add "<nas minhas palavras>"` | cria o card e já o assume nesta máquina. O título é a primeira linha; o planner refina o resto | `new --take` |
| `berimbau ok [card]` | aprova o portão ou responde à pergunta do agente | `approve` |
| `berimbau back [card] "<motivo>" [--to <etapa>]` | em **qualquer** estado aberto: para a run se houver, e o card volta para a etapa (a atual, por padrão) com o motivo como feedback do agente | `reject`, `move` com motivo, cancel + new |
| `berimbau` | abre o painel; fora de um terminal, imprime o status de todos os boards | `status`, `inbox -i` |

- **O card é opcional** em `ok` e `back` quando só um card do board espera por você. Com mais de um,
  o comando lista quais e pede o id.
- **`back` em qualquer estado** é a única mudança no engine que não é só de CLI. O `rejected` passa a
  valer também em `running`, `idle` e `interrupted`. O engine sinaliza a run como já faz no `move`
  (`engine.go:302`), e o fold entra na etapa **mantendo** o feedback. Isso quebra a regra atual do
  fold (`state.go:577`), e cards antigos continuam lendo igual porque nenhum evento antigo muda de
  sentido.
- `take`, `approve`, `reject`, `move` e `new` ficam por uma versão como apelidos escondidos, avisando o
  nome novo, e depois saem.
- `status`, `card`, `report`, `stop`, `cancel`, `assign`, `update`, `doctor`, `upgrade`, `serve` e
  `service` continuam, sem mudança. Ganham `--all` onde faz sentido.

### 4. O painel e o widget

- `berimbau` sem argumentos abre o painel: todos os boards do registro, os cards de cada um, e no
  topo o que espera por você. Teclas: `o` ok, `b` back (abre o editor de motivo), `a` add, `enter`
  detalhe do card, `p` abre o PR, `q` sai.
- O painel reaproveita o `inbox -i` (`internal/cli/inbox.go`): a decodificação de teclas, o editor de
  motivo, a confirmação, a checagem de card mudado antes de gravar e a busca do PR. A mudança é o
  callback `open` passar a receber o board.
- O widget do tclock continua o mesmo (`kit/tclock`). Ele passa a ler o registro, por
  `berimbau status --all --json` e `inbox --all --json`, e o popup abre o painel.
- O JSON de `status` e `inbox` ganha um campo `v` (versão do formato), porque agora o widget depende
  dele em contrato.
- O `tclock.toml` deixa de listar projetos.

## O que muda para os dois boards desta máquina

1. Uma config só, com `wip = 3`, e `max_wip = 1` no berimbau, para manter o comportamento de hoje.
2. `boards.toml` com berimbau e webshop.
3. `berimbau service install`. Os dois ticks soltos saem: eles são parados pelo pid, depois que o
   serviço estiver de pé.
4. `berimbau.toml` e `webshop.toml` saem; `tclock.toml` perde a lista de projetos.

## Ordem dos cards

Cada card com teste, mutação e o binário real, como os anteriores. Os cards 1 a 3 (versão e upgrade;
registro e config por máquina; `serve` e `service install`) foram entregues.

4. **`add`, `ok` e `back`:** inclui a mudança no fold do `rejected`.
5. **O painel:** `berimbau` sem argumentos, a partir do `inbox -i`; o widget lê o registro.
6. **Migração desta máquina e fim dos apelidos:** feita por mim com o dono, fora dos cards, porque
   mexe em processos vivos e em configs pessoais.

## Opções descartadas

1. **Daemon dono do estado (forma A).** Cria uma segunda cópia do estado e dois caminhos para cada
   comando.
2. **Um serviço por board (`service install` em cada projeto).** É o problema de antes com outro
   nome: N processos que não sabem da capacidade uns dos outros.
3. **Container para o serviço.** O berimbau precisa do git, do `gh` e do login do Claude do host.
   Isolar os agentes em container continua uma ideia separada, para depois.
4. **Nomes em português (`volta`).** Todo nome do produto é inglês (`CLAUDE.md`, `TestVocabularyListsEveryName`), então o `volta` pedido pelo dono vira `back`.

## Decidido pelo dono em 2026-12-09

- **Forma B** aprovada: um serviço que só move os boards; o estado continua nos stores.
- **Capacidade da máquina:** `wip = 3`, com `max_wip = 1` no berimbau.
- **`back` num card rodando:** volta para a mesma etapa, e o agente recomeça com o motivo.
