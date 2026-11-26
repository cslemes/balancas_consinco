# OpenTelemetry local

O serviço Windows envia traces e métricas por OTLP/HTTP para um
OpenTelemetry Collector no mesmo servidor. O receptor escuta apenas em
`127.0.0.1:4318`. Na primeira etapa, o Collector escreve os eventos no
seu log para validar a instrumentação. O Collector não armazena um
histórico consultável. Um painel local pode ser acrescentado depois,
quando houver necessidade de consultar histórico.

O Collector é o ponto de integração com a ferramenta de monitoramento
que for escolhida depois. O serviço Go usa apenas o SDK do OpenTelemetry
e o protocolo OTLP. Quando houver um destino, configurar no Collector
um exportador compatível com os sinais aceitos por esse destino.
Credenciais e políticas de envio ficam na configuração do Collector.
Histórico e painéis ficam a cargo da ferramenta escolhida.

Se o destino for Sentry, verificar quais sinais o projeto pode receber
via OTLP e mapear os sinais suportados. Captura de exceções com stack
trace e agrupamento de erros são requisitos separados da exportação
de spans e métricas.

## Configuração proposta

```toml
[telemetry]
enabled = true
endpoint = "http://127.0.0.1:4318"
```

O padrão de `enabled` será `false`. Os logs atuais continuam no arquivo
configurado em `[logging]`. A primeira versão exporta somente métricas
e traces.

## Sinais

- Um trace por ciclo Oracle, com etapas para consulta, exportação por
  loja, entrega SFTP e gravação do checkpoint.
- Um trace por varredura SFTP, tanto no modo independente como na
  coleta de cargas manuais do modo Oracle.
- Contadores e tempos por operação e resultado, além da quantidade de
  arquivos entregues e lojas pendentes. O número da carga fica nos
  traces. As métricas usam rótulos com valores limitados.

## Falhas e validação

Exportar em segundo plano, com timeout e fila limitada. Se o Collector
ficar indisponível, as rotinas do Oracle e do SFTP continuam. O
encerramento dá um prazo curto ao exportador para enviar eventos pendentes.
Enviar somente atributos definidos pelo app, como etapa, loja e carga.
Credenciais, DSNs, caminhos e conteúdo dos arquivos ficam fora dos eventos.

Validar com o receptor local que um ciclo gera os sinais esperados e que
o serviço continua com o Collector desligado. Nenhuma instalação precisa
de Docker.
