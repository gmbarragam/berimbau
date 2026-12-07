# Proposta: o mapa do fluxo, tirado do código (`berimbau flow` e `berimbau graph`)

Status: a parte 1 (`berimbau flow --json`, passos 1 e 2) está implementada, em
`docs/v1-engine-core.md` §19. O `berimbau graph` e a trilha no widget não. Escrita em 2026-12-07.

## Objetivo

Ver como o board funciona, e onde cada card está nele, a partir do que o motor de fato faz e não de
um diagrama escrito à mão. A ideia vem do ThePrimeagen ("The Joy of coding is Gone", por volta de
8:40). Ele reescreveu o programa em máquinas de estado e criou um `visualize` que gera o JSON de cada
uma a partir do código real. Assim ele vê os passos, as condições de erro e o que está rodando, e
entende um sistema que a IA ajudou a escrever.

O berimbau já é uma máquina de estado: `Decide` é uma tabela de 18 regras (`decide.go`), e o
`board.toml` diz as etapas. Falta mostrar.

## Duas peças

### 1. `berimbau flow --json`: o fluxo como dado

Só lê, como `status --json`. Devolve as etapas do board carregado e as transições entre elas:

```json
{
  "flow": "64bc8d7a4e7f",
  "flow_problem": "dirty",
  "steps": [
    {"id": "build", "role": "execution", "agents": ["builder"], "enter": [], "exit": ["tests"],
     "gate": "none", "max_attempts": 2, "on_exhausted": "awaiting_human"}
  ],
  "edges": [
    {"from": "build", "to": "pr", "on": "exit_pass"},
    {"from": "build", "to": "build", "on": "exit_fail", "note": "new attempt with the feedback"},
    {"from": "build", "to": "@human", "on": "exhausted", "note": "attempts used up; resumes used up"},
    {"from": "@human", "to": "build", "on": "reject"}
  ]
}
```

`flow_problem` (`not_git`, `uncommitted` ou `dirty`) só aparece quando há problema. Com `dirty`, o
mapa vem da árvore de trabalho e o `flow` é o do HEAD.

Tipos de transição (`on`): `new`, `exit_pass`, `exit_fail`, `enter_fail`, `exhausted`,
`gate_approve`, `gate_reject`, `reject`, `timeout`, `stopped`, `done`, `too_heavy`. Pseudo-nós: `@new`, `@human`,
`@done`, `@failed`.

**O ponto que impede o mapa de mentir:** as transições não são escritas à parte. O motor ganha uma
função `Transitions(board) []Edge`, e um teste confere que cada resultado dos testes de tabela de
`Decide` (lançar, nova tentativa, parar para humano, avançar) corresponde a uma transição que ela
declara. Se alguém mudar uma regra de `Decide` sem atualizar `Transitions`, o teste falha. É o
"posso ver que estou chamando o código real" do Prime.

### 2. `berimbau graph`: o fluxo desenhado

```
berimbau graph                      # Mermaid do board inteiro
berimbau graph --card 01m977…       # o mesmo, com o card marcado: por onde passou, onde está
berimbau graph --format text        # para o terminal e o popup do widget
berimbau graph --format dot         # Graphviz
```

O board do webshop, como `graph` o desenharia hoje:

```mermaid
flowchart LR
  new([new]) --> plan
  plan["plan<br/>planner"] -->|ok| build
  build["build<br/>builder<br/>exit: tests"] -->|tests ✓| pr
  build -.->|tests ✗, tenta de novo| build
  pr["pr<br/>shipper<br/>enter: tests · exit: pr-synced"] -->|✓| review
  review["review<br/>fixer<br/>exit: tests · review · pr-synced"] -->|✓| validate
  review -.->|review ✗ até 3x| review
  validate["validate<br/>só checks: tests · pr-synced"] -->|✓| done([done])
  build & pr & review -.->|tentativas esgotadas| human{{espera você}}
  validate -.->|check ✗| human
  human -.->|reject| review
```

Com `--card`, as etapas visitadas ficam marcadas, a atual destacada e cada aresta percorrida traz
quantas vezes (por exemplo `review ✗ 2x`).

O formato `text` cabe num terminal:

```
plan ✓ ─▸ build ✓ ─▸ pr ✓ ─▸ review ● ─▸ validate ─▸ done
                              ↺ review ✗ 1/3: "sem teste para o caso de pagamento parcial"
                              ✗ esgotado → espera você → reject volta para review
```

## Onde cada um aparece

| Lugar | O que mostra | De onde vem |
|---|---|---|
| Widget do tclock, linha do card | trilha `plan ✓ ▸ build ✓ ▸ review ●` | `flow --json` + `status --json` |
| Widget do tclock, popup `d` | o `graph --card <id> --format text` daquele card | `graph` |
| PR que muda o `board.toml` | o Mermaid antes e depois | `graph`, num check opcional que comenta no PR |
| Docs do projeto | o mapa atual do board | `graph` |

O GitHub renderiza Mermaid em Markdown, então o mapa num PR ou num `.md` não precisa de ferramenta.

## Decisões

| Decisão | Por quê |
|---|---|
| Fluxo como dado (`flow --json`) separado do desenho (`graph`) | o widget, o PR e as docs desenham de jeitos diferentes; o dado é um só |
| `Transitions` no motor, presa a `Decide` por teste | um diagrama mantido à mão envelhece; o do Prime vale porque sai do código |
| Mermaid como formato padrão | o GitHub mostra sem instalar nada; `dot` para quem quiser |
| Nada de servidor nem página web agora | `graph` imprime texto; uma página pode ler o mesmo JSON depois |

## Opções descartadas

1. **Desenhar a partir do `board.toml` sozinho.** Mostra as etapas, mas não as setas de falha, de
   tentativa e de `reject`. Essas regras vivem em `Decide`, e é justamente o que se quer ver.
2. **Gerar o diagrama dos testes de `Decide`.** Os testes cobrem casos, não o board de quem usa.
3. **Um visualizador dentro do tclock.** O mapa inteiro não cabe numa faixa embaixo do relógio. O
   widget mostra só a trilha e o pedaço do card.

## Ordem de implementação (se aprovado)

1. `Transitions(board)` e o teste que a prende a `Decide`. Mutação: remover uma transição faz o teste
   falhar.
2. `berimbau flow --json`, com teste de formato.
3. `berimbau graph` em `text` e `mermaid`, com `--card`. Prova: o mapa do webshop renderizado no
   GitHub.
4. A trilha no widget do tclock (proposta `tclock-widget.md`).
