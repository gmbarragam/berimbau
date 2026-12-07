# Proposta: um widget do berimbau para o tclock do Akita

Status: proposta, nada implementado. Escrita em 2026-12-07. A trilha de decisões está em
`.audit/tclock-widget.tsv`.

## Objetivo

Olhar o relógio do terminal e ver, de relance, o que o berimbau está fazendo e o que espera por você,
com a mesma cara dos widgets que já vêm no `tclock` do Akita.

O alvo é o **fork do Akita** (`akitaonrails/clock-tui`, binário `tclock`, testado na v0.16.0), não o
clock-tui original. O que importa desse fork: widgets por comando, a faixa `position = "bottom"`, os
popups por tecla e, principalmente, os **temas** (`default`, `evangelion`, `nerv`) que o relógio e
os widgets compartilham, com `Shift+T` trocando os dois juntos.

## Como fica

Maquete estática renderizada pelo próprio `tclock` (o texto é fixo; as cores, os glifos e o
cabeçalho são os do tema de verdade), acima do `tclock-system-health` que vem com o fork:

![tema nerv](tclock-widget/nerv.png)

![tema evangelion](tclock-widget/evangelion.png)

```
● Berimbau · 1 waits on you · 2 running · US$ 4.10 today

▲ webshop  waits on you  Pet allergies on the booking form  gate · plan
◆ webshop  running       Charge at delivery                 review · round 2 · turn 14
◆ webshop  running       WhatsApp reminders for tomorrow    build · turn 31
▣ berimbau store unavailable  ai-memory did not answer in 8 s
```

## O padrão do fork, e como o widget o segue

O widget de referência é o `tclock-system-health`, que vem no release. O berimbau copia o contrato
dele, não só a ideia:

| O fork faz (system-health) | O widget do berimbau faz |
|---|---|
| `title = ""` e desenha o próprio cabeçalho `● System Health · problems detected` | `title = ""` e `● Berimbau · <o mais urgente> · <o resto>`. O `●` tem a cor do pior estado |
| `position = "bottom"`: faixa de largura total, altura pelo conteúdo | também `bottom`, porque uma linha por card precisa de largura |
| Variáveis semânticas por tema: `G` ok, `Y` aviso, `R` erro, `D` secundário, `B` título, `LBL` rótulos | os mesmos seis papéis, com as cores num arquivo de paletas (ver "Paletas") |
| Glifos por tema: `default` ✔ ▲ ✖; `evangelion` ◆ △ ▣; `nerv` ◆ ▲ ▣ | os mesmos: rodando = OK, espera você = aviso, store fora = erro |
| Tema: `--theme`, depois `TCLOCK_SYSTEM_HEALTH_THEME`, depois `TCLOCK_WIDGET_THEME`, depois `default` | `--theme`, depois `TCLOCK_BERIMBAU_THEME`, depois `TCLOCK_WIDGET_THEME`, depois `default`. Com `Shift+T` o widget troca junto com o relógio no próximo refresh |
| `--list-themes` | igual |
| Popup `d` com `args = ["--details"]` | igual: o detalhe de cada item e o comando para agir |
| Tema novo = uma função `theme_<nome>` com as seis variáveis, sem cor espalhada na lógica | mesma regra: a lógica só fala em `ok`, `warn`, `err`; o tema decide a cor |

## Paletas

O widget não fica preso aos temas do Akita. As cores de cada papel vêm de
`~/.config/berimbau/tclock-themes.toml`:

```toml
[themes.meu]
ok = "#3AA99F"      # rodando
warn = "#DA702C"    # espera você
err = "#D14D41"     # falhou, store fora
dim = "#878580"     # secundário
title = "#CECDC3"   # "Berimbau" no cabeçalho
label = "#4385BE"   # nome do projeto
glyphs = ["◆", "▲", "▣"]   # ok, warn, err (opcional)
```

- O nome do tema vem do tclock (`TCLOCK_WIDGET_THEME`). O widget procura esse nome no arquivo, depois
  nas paletas embutidas, e por fim usa `default`.
- Já vêm embutidas `default`, `evangelion` e `nerv`, com os códigos do `tclock-system-health`
  (tabela abaixo), para não destoar do relógio nesses temas.
- O formato é o mesmo do `theme.toml` do fork do miillerb (cor por nome, hex ou índice 0–255), para
  que um tema seu tenha o mesmo nome e a mesma sintaxe no relógio e no widget.
- Uma cor inválida derruba só aquele tema, com o erro na primeira linha do widget.

Hoje, um tema que o tclock do Akita não conhece pinta o widget, mas o relógio fica no visual padrão.
A seção "O que muda no tclock" resolve isso sem fork.

Códigos embutidos (do `tclock-system-health` v0.16.0):

| Tema | `G` ok | `Y` aviso | `R` erro | `D` secundário | `B` título | `LBL` rótulo |
|---|---|---|---|---|---|---|
| `default` | `32` | `33` | `31` | `2` | `1` | `1;36` |
| `evangelion` | `38;5;118` | `38;5;208` | `38;5;196` | `38;5;103` | `1;38;5;171` | `1;38;5;99` |
| `nerv` | `38;5;48` | `38;5;214` | `38;5;196` | `38;5;242` | `1;38;5;214` | `1;38;5;208` |


## O que mostra

- **Cabeçalho:** a contagem mais urgente primeiro (`N waits on you`), depois `N running`, e o custo do
  dia quando houver. Sem nada: `● Berimbau · idle`, em `D`.
- **Uma linha por card** que espera você ou está rodando, os que esperam primeiro:
  `<glifo> <projeto> <estado> <título> <etapa · detalhe>`. O detalhe é a rodada de revisão e o turno
  do agente, quando existem.
- **Trilha de etapas** em cada linha de card, quando a largura deixa:
  `plan ✓ ▸ build ✓ ▸ pr ✓ ▸ review ● ▸ validate`. `✓` passou, `●` está aqui, sem marca falta.
  Em largura curta vira `review 4/5`. A ordem das etapas vem de `berimbau flow --json` (proposta
  `flow-graph.md`), não do widget.
- **No máximo 6 linhas.** Passando disso, `+N more · press d`.
- **Popup `d`:** cada item com o motivo completo e o comando para agir (`berimbau approve|reject|take
  <id>`), mostrado só como texto. O widget nunca age. Cada card mostra também o seu pedaço do mapa:
  o check que falhou, a rodada de revisão e para onde volta com `reject`, como `berimbau graph
  --card <id> --format text` desenha.

## De onde vêm os dados

- Só `berimbau status --json` e `berimbau inbox --json`, que a CLI documenta como "writes nothing". O
  widget não abre arquivos do board nem chama nada que decida.
- Um projeto por entrada em `~/.config/berimbau/tclock.toml` (`path`, `config` opcional, `name`
  opcional), ou `--project PATH[=CONFIG]`. Sem nada, o diretório atual se tiver `.berimbau/`.
- A largura vem de `TCLOCK_WIDGET_WIDTH` quando o tclock a informa (fork do miillerb, e proposta
  abaixo para o do Akita), senão de `COLUMNS`, senão 100.
- Cada chamada tem limite próprio de 8 s, abaixo dos 30 s do `tclock`. Um projeto lento vira uma linha
  `▣`, nunca um widget travado.

## Quando falha

| Situação | Linha |
|---|---|
| `berimbau` fora do PATH | `▣ berimbau not found` |
| store indisponível (exit 3) ou tempo esgotado | `▣ <projeto> store unavailable` |
| projeto sem `.berimbau/` | `▣ <projeto> no board` |
| outro erro | `▣ <projeto> error: <motivo curto>` |

O código de saída é sempre 0, porque o `tclock` mostra o stdout.

## Configuração (quando existir)

```toml
[clock]
widget_themes = ["nerv", "evangelion", "default"]

[[clock.widgets]]
title = ""
command = "tclock-berimbau"
refresh_secs = 60          # 300 com o store ai-memory
position = "bottom"

[[clock.widgets.popup_actions]]
key = "d"
label = "details"
args = ["--details"]
```

## Onde mora e em que linguagem

- **Kit opcional no repositório do berimbau, `kit/tclock/`**, como o `kit/claude/runner`. O motor não
  depende dele (o teste `TestEngineDoesNotDependOnKit` continua valendo). Num repositório separado,
  uma mudança no JSON do `status` quebraria o widget sem que o PR do motor percebesse.
- **Bash, como o `tclock-system-health`**, se der para ler o JSON sem dependência; senão python3 só
  com a biblioteca padrão. Bash deixa o arquivo de temas idêntico ao do Akita e permite mandar o
  widget como contribuição para o próprio fork, em `examples/widgets/`. Decido isso com um teste de
  tamanho: se o parser de JSON em bash passar de ~40 linhas, vai python.

## O que muda no tclock: nada obrigatório, dois PRs genéricos

O widget é um comando externo. A trilha, o popup e as paletas próprias funcionam no tclock do Akita
como ele está. **Não precisa de fork.** Duas coisas ficariam melhores com mudanças no tclock, e as
duas servem a qualquer widget, não só ao berimbau:

| Mudança | Para quê | Quem já fez |
|---|---|---|
| Registro de temas em `theme.toml` (cinco cores do relógio por tema, entra no `Shift+T`, lembra o último) | o relógio também segue um tema seu, sem recompilar | miillerb, no fork dele (`docs/theme-registry.md`), nunca enviado ao Akita |
| `TCLOCK_WIDGET_WIDTH` para cada widget | o widget sabe a própria largura, em vez de adivinhar | miillerb, no mesmo fork |

Plano, nesta ordem:

1. Falar com o miillerb: o código é dele. O melhor é ele mesmo abrir os dois PRs no Akita. Se ele
   não quiser, portamos os dois commits com o crédito dele (`Co-authored-by`).
2. Dois PRs pequenos e separados no `akitaonrails/clock-tui`, cada um com teste, no estilo dos que
   ele já aceitou (#3 grupos, #4 XDG, #10 clima).
3. O widget do berimbau não espera por isso: usa `TCLOCK_WIDGET_WIDTH` e o tema quando existirem, e
   funciona sem eles.

**Fork só como último recurso:** se o Akita recusar e você quiser o relógio no seu tema. Seria um
fork que carrega só esses dois commits por cima do dele, rebaseado a cada release, sem divergir em
mais nada. Um fork que junte tudo (relógio, widgets, temas) viraria mais um projeto para manter, e
nenhum dos 17 forks atuais conseguiu voltar para o original depois de divergir.

Opcional, para o futuro: oferecer o próprio `tclock-berimbau` ao Akita como exemplo em
`examples/widgets/`, como o `tclock-weather` entrou.

## Limites

- **Polling.** O widget só sabe o que havia no último refresh. Cada refresh lê o board inteiro, duas
  vezes por projeto.
- **Turno do agente** só aparece com o runner do claude, que escreve `progress.json`.
- **Largura** conta caracteres, não colunas.

## Opções descartadas

1. **Um subcomando `berimbau widget`.** Cor, tema e layout de um relógio são apresentação; o motor fica
   fora disso.
2. **Widget na linha de colunas (`position = "auto"`).** A linha divide a largura com até 6 widgets, e
   um card por linha não cabe. A faixa de baixo é o lugar do system-health pelo mesmo motivo.
3. **Só as paletas do Akita.** Prenderia o widget a três temas. Ficou: paletas próprias, com as dele
   embutidas.
4. **Um fork do tclock que faça tudo.** Ver "O que muda no tclock".
5. **Convive com o `tclock-agents`** (fork matlopes-lab), que lista as sessões de agentes rodando. Ele
   mostra quem está rodando; o berimbau mostra o que estão fazendo no board e o que espera você.

## Próximos passos

1. Se aprovado: implementar no kit (com testes contra um `berimbau` falso e a prova no `tclock` real,
   nos três temas).
2. Oferecer o widget ao fork do Akita como exemplo em `examples/widgets/`.
3. Custo por card no popup, a partir de `berimbau report`.
