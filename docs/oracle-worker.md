# Worker de exportação Toledo MGV

## Execução

O binário inclui o subcomando `oracle` para polling contínuo e
`oracle run --loja 7` para execução avulsa. Os comandos SFTP seguem no
mesmo binário. O worker usa `database/sql` com go-ora, pool pequeno,
timeouts configuráveis, logs com slog e cancelamento por SIGINT e SIGTERM.
O polling padrão é de dois minutos. A simulação consulta o Oracle e mostra
as lojas elegíveis. O modo de simulação deixa a execução da package
a entrega SFTP e a atualização do checkpoint desativadas.

## Detecção e retomada

O worker lê o maior número emitido em `TB_ULTCARGAPDV` e usa esse valor
como limite superior fixo do ciclo. O Acrux só registra essa emissão
depois de concluir e confirmar as alterações em `TB_PRODPRECO`.
A consulta em `TB_PRODPRECO` considera
`NROCARGA > checkpoint AND NROCARGA <= limite` e filtra produtos por
`EXISTS` em `MAP_PRODCODIGO` com `TIPCODIGO = 'B'`. O processamento
considera apenas as lojas da lista ativa que aparecem no resultado.

O estado persistente guarda o checkpoint global e as lojas já concluídas
no lote em andamento. O worker grava o lote antes de processá-lo, salva
cada loja após a entrega SFTP e, quando todas terminarem, avança o checkpoint
global para o limite do ciclo. Um lote sem lojas elegíveis avança diretamente.
Em caso de falha, a retomada usa o mesmo limite e tenta apenas as lojas
pendentes. Uma falha em uma loja não impede a tentativa das demais.
A execução avulsa não altera o checkpoint.

## Oracle e arquivos

As views oficiais Toledo leem os preços vigentes de `CONSINCO.MRL_PRODEMPSEG`.
A chamada a `SP_GERAPROMOCAO` calcula as ofertas ativas para a loja e o segmento.
Em seguida, `SP_VALIDAPRECO` aplica as alterações pendentes e consolida os preços
que serão lidos pelas views. Essa ordem reproduz o fluxo observado no trace
da tela `frmCargaSoftIntegracao` do Consinco C5.

## Exportação e entrega

1. Consultar o segmento principal da loja. Na mesma transação, chamar
   `SP_GERAPROMOCAO(:segmento, :emp, NULL, :usuario)` e depois
   `SP_VALIDAPRECO(:segmento, :emp, :usuario, 'T', 'N')`. O parâmetro
   `'T'` aciona `fExp_BalToledoPrix4`, que grava os arquivos oficiais
   em `/remote/BALxx` via `UTL_FILE`. O Consinco controla o layout e a geração.
2. Após o sucesso das chamadas e do commit, registrar a exportação como
   pronta para entrega. As gravações via `UTL_FILE` não são revertidas pelo
   rollback Oracle. Uma falha nessa fase deixa a loja pendente. Uma queda entre o commit e
   a gravação do estado pode repetir a exportação e a auditoria.
3. Reaproveitar `internal/service` para entregar somente a pasta da loja
   selecionada. O sincronizador atual percorre todas as pastas compatíveis
   e precisa de um ponto de entrada por loja. Publicar os auxiliares antes
   de `TXITENS.TXT` na pasta final e remover os arquivos SFTP após a entrega.
   O modo Oracle deve ser o único consumidor dessas pastas enquanto o lote
   estiver em processamento.
4. Confirmar a conclusão da entrega e da limpeza remota antes de marcar a
   loja como concluída. Se o SFTP falhar, retomar a entrega pendente sem
   repetir as procedures quando a fase de exportação já estiver registrada.
   Uma pasta vazia por si só não comprova entrega. Persistir o manifesto
   do lote e o progresso necessário para retomar uma entrega parcial.

O worker insere a auditoria em `MRL_LOGEXPORTACAO` após as procedures e
antes do commit, seguindo o script manual `processar_carga_balanca_banco.py`.

## Configuração e comandos

Adicione a seção abaixo ao `config.toml` ou copie o
[`config.toml.example`](../config.toml.example).

```toml
[oracle]
dsn = "oracle://servidor:1521/nome_do_servico"
user = "usuario_oracle"
password = "senha_oracle"
# Vazio usa o mesmo usuário da conexão.
audit_user = ""
interval = "2m"
timeout = "5m"
checkpoint = "oracle-checkpoint.json"
```

O usuário de auditoria pode ficar vazio para usar o usuário da conexão.
Os comandos Oracle, inclusive a simulação, leem essa seção. As flags de
intervalo, timeout e checkpoint sobrescrevem os valores do arquivo quando
informadas. Mantenha o arquivo com credenciais fora do Git.

Configure o SFTP no `config.toml`, incluindo o fingerprint e
`sync.remote_base_dir = "/remote"` caso esse seja o caminho visível à
conta SFTP. O exportador busca `BAL01`, `BAL03` etc. e usa
`sync.folder_pattern` para mapear os diretórios locais. O padrão mantém
os zeros à esquerda, por exemplo `BAL01` vai para a subpasta `01`.
Se o MGV monitora a subpasta `1`, use `folder_pattern = '(?i)^bal0*(\d+)$'`
na seção `[sync]` do TOML para descartar os zeros à esquerda. O worker
exige que o destino local já exista. Confirme que ele é a pasta monitorada
pelo MGV antes de ativar a entrega.
Use um caminho absoluto em um diretório existente para o checkpoint na
execução contínua.
O primeiro ciclo sem checkpoint parte da carga zero e agrupa as
alterações disponíveis por loja.

```sh
balancas-sync oracle --dry-run
balancas-sync oracle --config config.toml
balancas-sync oracle run --loja 7 --dry-run
balancas-sync oracle run --loja 7 --config config.toml
```

Use o mesmo checkpoint para o daemon e as execuções avulsas. O lock do
checkpoint impede duas execuções Oracle simultâneas com o mesmo caminho.
Se uma execução avulsa falhar após iniciar, repita o comando para a mesma
loja para retomar a operação pendente.

## Serviço Windows

Em `[sync]`, defina `sftp_independent = false` para selecionar o Oracle.
Mantenha as credenciais SFTP e preencha a seção `[oracle]`. O serviço
consulta o Oracle no intervalo `oracle.interval` e tenta a entrega
assim que a exportação da loja for confirmada. Essa entrega não espera pelo timer SFTP. Se falhar, o próximo ciclo
Oracle retoma a pendência. A cada `sync.interval_seconds`, o mesmo serviço
varre o SFTP para recolher cargas geradas manualmente. A varredura pula
as pastas reservadas por entregas Oracle pendentes e não roda em paralelo
com o ciclo Oracle.

O valor padrão `sftp_independent = true` mantém a sincronização SFTP
periódica, com intervalo `sync.interval_seconds`. O comando `start`
também segue essa seleção. O comando `oracle` continua explícito.

Se o serviço já estiver registrado, reinicie-o após trocar o executável
e editar o TOML. Rode em PowerShell como administrador, usando o mesmo
arquivo informado no registro do serviço:

```powershell
.\balancas-sync.exe service restart --config C:\balancas_sync\config.toml
```

Um checkpoint relativo no TOML é resolvido a partir da pasta do próprio
`config.toml`, inclusive ao executar pelo serviço. Se você já usava um
checkpoint em outra pasta, aponte `oracle.checkpoint` para o arquivo
existente com um caminho absoluto.
