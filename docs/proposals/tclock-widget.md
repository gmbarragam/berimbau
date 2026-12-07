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
| Variáveis semânticas por tema: `G` ok, `Y` aviso, `R` erro, `D` secundário, `B` título, `LBL` rótulos | as mesmas seis, com os **mesmos códigos** de cada tema (tabela abaixo), copiados do script do Akita |
| Glifos por tema: `default` ✔ ▲ ✖; `evangelion` ◆ △ ▣; `nerv` ◆ ▲ ▣ | os mesmos: rodando = OK, espera você = aviso, store fora = erro |
| Tema: `--theme`, depois `TCLOCK_SYSTEM_HEALTH_THEME`, depois `TCLOCK_WIDGET_THEME`, depois `default` | `--theme`, depois `TCLOCK_BERIMBAU_THEME`, depois `TCLOCK_WIDGET_THEME`, depois `default`. Com `Shift+T` o widget troca junto com o relógio no próximo refresh |
| `--list-themes` | igual |
| Popup `d` com `args = ["--details"]` | igual: o detalhe de cada item e o comando para agir |
| Tema novo = uma função `theme_<nome>` com as seis variáveis, sem cor espalhada na lógica | mesma regra: a lógica só fala em `ok`, `warn`, `err`; o tema decide a cor |

Códigos de cada tema (do `tclock-system-health` v0.16.0):

| Tema | `G` ok | `Y` aviso | `R` erro | `D` secundário | `B` título | `LBL` rótulo |
|---|---|---|---|---|---|---|
| `default` | `32` | `33` | `31` | `2` | `1` | `1;36` |
| `evangelion` | `38;5;118` | `38;5;208` | `38;5;196` | `38;5;103` | `1;38;5;171` | `1;38;5;99` |
| `nerv` | `38;5;48` | `38;5;214` | `38;5;196` | `38;5;242` | `1;38;5;214` | `1;38;5;208` |

Assim, quando o Akita mudar uma paleta, a mudança é copiar seis códigos. Se ele um dia extrair as
paletas para um arquivo comum, o widget passa a ler de lá.

## O que mostra

- **Cabeçalho:** a contagem mais urgente primeiro (`N waits on you`), depois `N running`, e o custo do
  dia quando houver. Sem nada: `● Berimbau · idle`, em `D`.
- **Uma linha por card** que espera você ou está rodando, os que esperam primeiro:
  `<glifo> <projeto> <estado> <título> <etapa · detalhe>`. O detalhe é a rodada de revisão e o turno
  do agente, quando existem.
- **No máximo 6 linhas.** Passando disso, `+N more · press d`.
- **Popup `d`:** cada item com o motivo completo e o comando para agir (`berimbau approve|reject|take
  <id>`), mostrado só como texto. O widget nunca age.

## De onde vêm os dados

- Só `berimbau status --json` e `berimbau inbox --json`, que a CLI documenta como "writes nothing". O
  widget não abre arquivos do board nem chama nada que decida.
- Um projeto por entrada em `~/.config/berimbau/tclock.toml` (`path`, `config` opcional, `name`
  opcional), ou `--project PATH[=CONFIG]`. Sem nada, o diretório atual se tiver `.berimbau/`.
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
3. **Paleta própria.** Ficaria destoando do relógio a cada `Shift+T`.

## Próximos passos

1. Se aprovado: implementar no kit (com testes contra um `berimbau` falso e a prova no `tclock` real,
   nos três temas).
2. Oferecer o widget ao fork do Akita como exemplo em `examples/widgets/`.
3. Custo por card no popup, a partir de `berimbau report`.
