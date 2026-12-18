# Azure deployment

`main.bicep` deploys the company-brain server to Azure Container Apps with
Azure Database for PostgreSQL flexible server (pgvector allow-listed), a
Key Vault, Log Analytics and a user-assigned managed identity.

## Deploy

```bash
az group create --name company-brain-rg --location westeurope
az deployment group create \
  --resource-group company-brain-rg \
  --template-file main.bicep \
  --parameters namePrefix=cbprod keyVaultName=cbprodkv \
    postgresAdminPassword='<from-bws>' llmApiKey='<from-bws>'
```

Secrets (`postgresAdminPassword`, `llmApiKey`) are `@secure()` parameters;
pass them from your secret store (for Vera: Bitwarden Secrets Manager items
`COMPANY_BRAIN_VERA_DATABASE_URL` parts and `COMPANY_BRAIN_VERA_LLM_API_KEY`).
They are never written to outputs or logs.

## Notes

- The container app pulls `ghcr.io/lucasfth/company-brain:latest` by default;
  set `imageName` to pin a release tag.
- The `azure.extensions` server configuration allow-lists the `vector`
  extension. Per-database activation still happens when company-brain runs its
  migrations (`CREATE EXTENSION IF NOT EXISTS vector;`).
- The managed environment sends container logs to the Log Analytics workspace.
- Scale: min 1, max 3 replicas. Several replicas are safe — the Dreamer takes
  a Postgres advisory lock, so only one replica dreams per night.
- Outputs: `appUrl`, `postgresFqdn`, `keyVaultName`.