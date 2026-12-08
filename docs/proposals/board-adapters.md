# Proposta: o GitHub Projects (ou qualquer board) como board do berimbau

Status: proposta, nada implementado. Escrita em 2026-12-06. A trilha de decisões está em
`.audit/board-adapters.tsv`.

## Objetivo

Poder usar o board do GitHub Projects como o lugar onde as pessoas veem e mexem nos cards, sem
perder o modo local atual e sem amarrar o berimbau ao GitHub. O mesmo encaixe deve servir para
Linear, Jira ou Trello.

## O que já existe e não muda

O berimbau tem três peças separadas, e a proposta mexe só na terceira:

| Peça | Hoje | Papel |
|---|---|---|
| Fluxo | `.berimbau/board.toml` no repositório | as etapas, os portões, os checks |
| Store | `store.Pages`: arquivos locais (`filestore`) ou ai-memory | a verdade: eventos só de criação, com detecção de adulteração |
| Interface | CLI (`status`, `card`, `inbox`, `approve`...) e notificadores | onde as pessoas veem e decidem |

A proposta é acrescentar uma **segunda interface**, o board externo, sem tocar no store. Os eventos
continuam a única fonte de verdade.

## Três formas possíveis, e a escolhida

1. **O GitHub como store** (os eventos viram comentários de issue ou itens do Project). Descartada.
   Comentários e campos do Project podem ser editados e apagados, e o store exige páginas só de
   criação com adulteração detectável (§7 do brief). Ler a história inteira a cada tick também
   gastaria a cota da API.
2. **O GitHub como espelho e entrada** (escolhida). O berimbau projeta cada card num item do board
   e lê de volta as intenções das pessoas: arrastar de coluna, aprovar, criar um card. Cada intenção
   vira um evento comum do berimbau, com o login do GitHub como autor. A identidade do berimbau já é
   `github:<login>` (§11), então o autor bate sem mapeamento.
3. **O GitHub Actions rodando o `tick`.** Fica fora desta proposta. Os agentes rodam na máquina de
   quem pegou o card (checkout, segredos, `claude`), e um runner do Actions não é essa máquina. Pode
   voltar como "acordar o `tick --forever` de alguém" via webhook, nunca como lugar onde o agente roda.

A forma 2 também resolve a pergunta "centralizador". Se cada pessoa tem seu store local, o board do
GitHub é o lugar comum onde todos veem tudo, mas cada card segue sendo executado na máquina de quem o
pegou. Para dividir o estado de verdade entre máquinas, o caminho continua sendo o store compartilhado
(ai-memory). Uma opção mais leve aparece em "Ideias à parte".

## A interface: `Tracker`

Um adaptador por tipo de board, todos atrás do mesmo contrato:

```go
package tracker

// A Tracker mirrors cards to an external board and reads back what people did there.
type Tracker interface {
	// Push makes the external item match the card. It is idempotent: pushing the same
	// view twice changes nothing and costs no write.
	Push(ctx context.Context, v CardView) (Ref, error)
	// Pull returns what people did on the board since cursor, oldest first.
	Pull(ctx context.Context, cursor string) ([]Intent, string, error)
}

// CardView is what the board shows: computed from the events, never stored.
type CardView struct {
	Card     state.Card // id, title, step, status, reason, hold, owner, attempts
	PR       string     // URL of the card's pull request, if any
	Ref      Ref        // the external item, once it exists
}

// Intent is one thing a person did on the board, as the berimbau command it stands for.
type Intent struct {
	Kind    string    // new | move | approve | reject | assign | stop | cancel
	Card    string    // berimbau card id ("" for new)
	Actor   string    // github:<login>
	At      time.Time
	Args    map[string]string // to: step, reason: text, title/body for new
	Source  string    // stable external id, e.g. "gh:item/PVTI_x@2026-12-06T21:03:00Z"
}
```

Decisões do contrato:
- **O berimbau aplica cada `Intent` pelo mesmo caminho do CLI.** `move`, `approve` e `reject` passam
  pelas mesmas regras de dono e de status. Uma intenção que o CLI recusaria é recusada também, e o
  próximo `Push` desfaz o arraste e comenta no item o motivo da recusa.
- **Idempotência por `Source`.** O evento gravado leva `source`, e uma intenção com um `Source` já
  visto é ignorada. Um `Pull` repetido depois de um crash não aplica nada duas vezes.
- **Quem roda:** uma passada de sincronização no fim de cada `tick`, como a dos notificadores, que já
  existe. Ela vem depois das ações do motor e sob o mesmo lock. `berimbau sync` roda só essa passada.
  Um `tick --watch --forever` ocioso não faz mais um `tick` a cada intervalo: ele só lê o status do
  board e roda o `tick` quando algo muda. Por isso uma sincronização que precisa ver mudanças no
  tracker tem de rodar como parte dessa consulta ociosa.
- **Configuração:** um bloco `[tracker]` no `board.toml`, que é versionado e vale para todo o time.
  As credenciais nunca ficam ali: vêm do `gh auth token` ou de uma variável de ambiente. Sem
  `[tracker]`, nada muda, e esse é o modo local de hoje.

```toml
[tracker]
kind    = "github-project"      # ou "linear", "jira", "trello", "none"
owner   = "gmbarragam"          # usuário ou organização
project = 3                     # número do Project
columns = { plan = "Plano", build = "Construção", pr = "PR", review = "Revisão", validate = "Validação" }
```

## O mapeamento para o GitHub Projects

| berimbau | GitHub Projects | Direção |
|---|---|---|
| card | item do Project: issue no repositório (preferido) ou rascunho | ambos |
| título e corpo | título e corpo da issue | ambos (`new`) |
| etapa (`step`) | campo de seleção única **Status**, uma opção por etapa mais "Entrada" e "Feito" | ambos (`move`) |
| status e motivo (`awaiting_human/gate`, `running`...) | campo de seleção única **Berimbau**: "Esperando você", "Rodando", "Parado", "Falhou"... | só berimbau → board |
| dono (`assign`) | assignee da issue | ambos |
| portão: `approve` / `reject` | comentário `/approve [nota]` ou `/reject <motivo>` na issue | board → berimbau |
| `stop` / `cancel` | comentário `/stop`, `/cancel` | board → berimbau |
| PR do card | link da PR no item (a PR "Closes #n" a issue) | só berimbau → board |
| tentativas, custo, último run | campos de texto ou número **Tentativas**, **Custo** | só berimbau → board |
| `report` | comentário com o resumo quando o card termina | só berimbau → board |
| card novo | issue nova na coluna "Entrada" | board → berimbau (`new`, sem `--take`) |

O `take` continua no CLI de propósito. Pegar um card quer dizer "rode na minha máquina, com meu
checkout e meus segredos", e o board não sabe qual máquina é. O board mostra quem pegou o card
(campo **Máquina**), e o `berimbau inbox` passa a listar os cards novos da Entrada.

Aprovar por comentário, e não por arraste, é deliberado. Arrastar para a próxima coluna parece
aprovar, mas é fácil fazer sem querer, e o portão do berimbau registra quem aprovou e qual run foi
julgado. Arrastar continua valendo como `move`, que tem as suas próprias regras.

## Como ler o board: polling, não webhook

Probe e documentação (2026-12-06):
- **Webhooks só para organizações.** Os eventos `projects_v2_item` estão disponíveis apenas para
  webhooks de organização e GitHub Apps com permissão de Projects na organização. Para um Project de
  usuário, como o de `gmbarragam`, não há webhook.
- **O payload não traz valor antigo e novo** de forma documentada. Mesmo com webhook, seria preciso
  comparar com o estado anterior.
- **Cota.** Um token de usuário tem 5.000 pontos por hora; uma consulta que lista os itens com os
  campos custa cerca de 1 ponto (o probe gastou 1). Fazer polling a cada 20 s custa cerca de 180
  pontos por hora, pouco.
- **Escrita tem limite secundário:** 80 escritas por minuto e 500 por hora, com pelo menos 1 s entre
  mutações. Por isso o `Push` compara antes de escrever e só manda o campo que mudou.
- **Escopo:** o token do `gh` desta máquina já tem `project` (leitura e escrita), confirmado.

Portanto o adaptador do GitHub faz polling: lê os itens com `updatedAt`, compara com o último
retrato salvo localmente e transforma as diferenças em `Intent`. Os comentários com `/approve` vêm
da API de comentários das issues, que tem cursor por data. Com uma organização e um GitHub App, o
webhook pode só acordar a passada mais cedo, sem mudar o modelo.

Mutações usadas, todas documentadas: `addProjectV2ItemById` (devolve o item existente se já estiver
lá, ou seja, é idempotente), `updateProjectV2ItemFieldValue` com `singleSelectOptionId`, e as de
issue para assignee e comentários (o Project não muda assignee pelo campo do item).

## Conflitos e falhas

- **O berimbau ganha.** O board é um espelho. Se alguém muda um campo que só o berimbau escreve, como
  **Berimbau** ou **Tentativas**, o próximo `Push` restaura o valor.
- **Arraste inválido** (mover para uma etapa que o fluxo não permite, ou de alguém que não é dono): é
  desfeito, com um comentário explicando o motivo.
- **GitHub fora do ar ou cota estourada:** a passada vira aviso, como um notificador que falha, e o
  `tick` segue. Nada se perde, porque a verdade está no store e o board se acerta na próxima passada.
- **Dois berimbaus no mesmo Project** (duas pessoas, cada uma com seu store local): cada item leva o
  id do card e a máquina, e cada berimbau só empurra e lê os cards que estão no seu store. Uma
  intenção para um card que não existe no store local é ignorada.

## Onde fica a verdade quando o time inteiro usa o berimbau

Pergunta do dono (2026-12-06): o ai-memory não seria a verdade? E, se todos usarem o berimbau, o
próprio berimbau não poderia ter rotinas que impeçam as corridas por card?

**Sim, a verdade compartilhada já é o ai-memory.** É o "modo compartilhado" do brief (§7 e §11), e o
`store/aimemory` já existe e passa a mesma suíte `storetest` do store local. O teste `Race` dessa suíte
dispara 20 processos criando a mesma página, e exatamente um vence. O servidor também carimba o autor
pela chave de cada pessoa, então ninguém se passa por outro. O board do GitHub continua sendo só a tela.

**Rotinas no cliente não substituem uma escrita condicional no servidor.** Toda rotina de cliente
lê o estado, decide e depois escreve. Entre a leitura e a escrita, outro cliente pode fazer o mesmo, e
os dois passam na checagem. Uma trava só é segura quando o próprio armazenamento recusa a segunda
escrita, com "crie só se não existir", compare-and-swap ou um token de cerca que o armazenamento
confere (Kleppmann). O berimbau já depende disso: a página `claims/<slot>` só pode ser criada uma vez.
O GitHub Projects não oferece isso. A API REST não aceita `If-Match` em escritas, e os campos do
Project não têm atualização condicional. Além disso, nem toda escrita passa pelo berimbau, porque a
interface do GitHub também escreve. O que o cliente consegue é detectar depois: dois claims para o
mesmo slot aparecem no fold e um é interrompido. Só que, a essa altura, os dois agentes já rodaram e
custaram, e os dois podem ter aberto PR.

**Três lugares para a verdade, com o que cada um garante:**

| | Criação atômica (trava) | Imutável / adulteração | Autor confiável | Precisa de servidor | Situação |
|---|---|---|---|---|---|
| Arquivos locais | sim (O_EXCL) | sim, na máquina | não se aplica | não | pronto; uma máquina só |
| ai-memory | sim (`create_only`, teste Race) | parcial: uma chave pessoal pode apagar (C7) | sim, pela chave | sim | pronto; carga não medida |
| Git (branch/refs de eventos) | sim, no GitHub também (probe de 2026-12-07, abaixo) | sim, com proteção contra force-push | pela assinatura do commit | não (o GitHub serve) | ideia; trava provada no GitHub |
| GitHub Projects | não | não | sim (ator da API) | não | só como tela |

**Probe no GitHub (2026-12-07, repositório privado descartável, apagado depois).** Oito processos
disputam a mesma ref `refs/berimbau/claims/<card>` ao mesmo tempo, cada um com um commit próprio sem
ancestral comum:

| Forma do push | Rodadas | Resultado |
|---|---|---|
| `git push origin <sha>:<ref>` (sem `+`) | 10 × 8 | 1 vencedor em todas; a ref remota é a do vencedor |
| `git push --force-with-lease=<ref>:0000…0000 origin <sha>:<ref>` | 10 × 8 | 1 vencedor em todas |
| sequencial, a ref já existe, push sem `+` | — | recusado (`non-fast-forward`) |
| sequencial, `--force-with-lease=<ref>:` (vazio ou zeros) **com** `+` | — | **sobrescreve**: o `+` força e ignora a lease |
| sequencial, `+<sha>:<ref>` sem lease (controle negativo) | — | sobrescreve, como esperado |

Conclusões: (1) a trava vale no GitHub, mas pela semântica, não pela concorrência. Nos pushes
forçados concorrentes também saiu um vencedor só, porque o GitHub recusa atualizações simultâneas da
mesma ref; isso não protege quem chega depois. (2) A forma segura é a lease explícita "espero que
não exista" (`--force-with-lease=<ref>:<zeros>`) **sem** `+`, ou um push sem `+` de commit sem
ancestral comum. Um store em git teria de usar só essas formas, com um teste que prove a recusa
sequencial. (3) Proteção de ref (ruleset bloqueando force-push e exclusão em `refs/berimbau/*`)
fecha o resto: sem ela, qualquer pessoa com push pode apagar um claim.

**Recomendação:** o ai-memory é a verdade do modo compartilhado, como já foi desenhado, e o board do
GitHub é a tela, por meio do `Tracker`. O store em git fica como alternativa para quem não quer manter
um servidor. Para o ai-memory estar pronto para um time:
1. um servidor que todos alcancem, com uma chave `aim_` por pessoa (§8 de `docs/v1-engine-core.md`);
2. um teste de carga com o volume de um projeto como o webshop, porque cada `tick` ainda lê o board
   inteiro;
3. a passada de notificação usando `Changed` em vez de `List`: o store já tem `Changed`, mas a passada
   ainda varre a lista toda;
4. contra a exclusão por chave pessoal: pedir ao ai-memory um grant só de criação; até lá, o
   cache local de cada máquina é a testemunha.

## Outros boards pelo mesmo contrato

| Board | Itens e colunas | Ler mudanças | Observação |
|---|---|---|---|
| GitHub Projects | itens + campo Status | polling GraphQL; webhook só em org | assignee e comentários via issue |
| Linear | issues + workflow states | webhooks por time, ou polling | tem "agents" nativos; mapeamento direto de estados |
| Jira | issues + transições do workflow | webhooks ou JQL `updated >=` | transições têm regras próprias: mapear `move` para a transição permitida |
| Trello | cards + listas | webhooks por board | sem campos tipados nativos; usar Power-Up de campos ou labels |
| `none` | — | — | o modo local de hoje |

Linear, Jira e Trello não foram pesquisados a fundo. A tabela é o ponto de partida e não foi
verificada.

## Plano em fases, cada uma verificável

1. **Spike de leitura (sem escrever em nada):** criar um Project de teste numa conta descartável ou
   numa organização de teste e medir a consulta de itens (custo, paginação, `updatedAt`). Também
   confirmar se o Project de usuário dispara algum evento. Critério: a consulta devolve, em uma
   chamada, a etapa e o status de 50 itens.
2. **Interface e adaptador `none`:** `tracker.Tracker`, a passada no `tick`, `berimbau sync` e o
   campo `source` nos eventos. Critério: com `kind = "none"`, a suíte inteira passa sem mudança de
   comportamento.
3. **`Push` para o GitHub (só espelho):** cards viram itens; etapa, status, dono e PR aparecem no
   board. Critério: um card do webshop atravessa o fluxo e o board mostra cada etapa, sem nenhuma
   escrita repetida (contada pelo log de mutações).
4. **`Pull`: arraste e comandos por comentário.** Critério: `/approve` na issue passa o portão com o
   autor certo; um arraste inválido é desfeito com comentário; o `Pull` repetido depois de um kill no
   meio não aplica nada duas vezes.
5. **Entrada:** uma issue nova na coluna "Entrada" vira um card novo, que aparece no `inbox` para
   alguém pegar.
6. **Segundo adaptador** (Linear ou Trello) para provar que o contrato não vazou detalhe do GitHub.

## Ideias à parte

- **Um store em git.** Uma alternativa leve ao ai-memory para compartilhar estado: páginas como
  arquivos num branch órfão `berimbau/events`, só de criação, com push fast-forward e sem
  reescrever. Assim o GitHub também guardaria a verdade, com histórico imutável e sem servidor novo.
  Seria outro `store.Pages`, independente desta proposta, porque store e board são eixos separados.
- **O agente do Copilot** já aceita issue atribuída pelo Project e mostra a sessão no board (changelog
  de 2026-03-26). O berimbau difere em rodar na máquina da pessoa, com portões e checks próprios. O
  board pode mostrar os dois lado a lado.

## Perguntas em aberto

1. ~~O Project fica na sua conta ou numa organização?~~ Decidido (2026-12-07): **conta pessoal**. Sem
   webhooks de Project, o `Pull` é por polling (seção acima) e a fase 1 mede o Project de usuário.
2. Um card precisa sempre de uma issue, ou rascunhos bastam para cards que não viram PR?
3. O comentário de relatório no fim do card: completo ou só o resumo com link?

## Fontes

- [Usar a API para gerenciar Projects](https://docs.github.com/en/issues/planning-and-tracking-with-projects/automating-your-project/using-the-api-to-manage-projects)
- [Referência GraphQL de Projects](https://docs.github.com/en/graphql/reference/projects)
- [Eventos de webhook](https://docs.github.com/en/webhooks/webhook-events-and-payloads)
- [Limites da API GraphQL](https://docs.github.com/en/graphql/overview/rate-limits-and-node-limits-for-the-graphql-api)
- [Automações nativas de Projects](https://docs.github.com/en/issues/planning-and-tracking-with-projects/automating-your-project/using-the-built-in-automations)
- [API REST de itens de Project](https://docs.github.com/en/rest/projects/items)
- [Issue: eventos de Projects para Actions](https://github.com/dessant/issue-states/issues/2)
- [Copilot coding agent a partir de issues](https://docs.github.com/en/copilot/using-github-copilot/coding-agent/using-copilot-to-work-on-an-issue)
- [Kleppmann: How to do distributed locking](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html)
- [GitHub: boas práticas da API REST (requisições condicionais)](https://docs.github.com/en/rest/using-the-rest-api/best-practices-for-using-the-rest-api)
- [GitHub: API de refs do git](https://docs.github.com/en/rest/git/refs)
- [Atividade de agentes em Issues e Projects](https://github.blog/changelog/2026-03-26-agent-activity-in-github-issues-and-projects/)
