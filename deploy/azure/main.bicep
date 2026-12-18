@description('Azure region for all resources.')
param location string = resourceGroup().location

@description('Base name prefix; resource names are derived from it.')
param namePrefix string

@description('Container image for the company-brain server.')
param imageName string = 'ghcr.io/lucasfth/company-brain:latest'

@description('Administrator login for PostgreSQL.')
param postgresAdminLogin string = 'cbadmin'

@description('Administrator password for PostgreSQL.')
@secure()
param postgresAdminPassword string

@description('PostgreSQL sku name.')
param postgresSkuName string = 'Standard_D2s_v3'

@description('Key Vault name; must be globally unique, 3-24 characters.')
param keyVaultName string

var envName = '${namePrefix}-env'
var appName = '${namePrefix}-cb'
var lawName = '${namePrefix}-logs'
var pgName = '${namePrefix}-pg'
var uaiName = '${namePrefix}-mi'

resource law 'Microsoft.OperationalInsights/workspaces@2022-10-01' = {
  name: lawName
  location: location
  properties: {
    sku: {
      name: 'PerGB2018'
    }
    retentionInDays: 30
  }
}

resource kv 'Microsoft.KeyVault/vaults@2023-07-01' = {
  name: keyVaultName
  location: location
  properties: {
    sku: {
      family: 'A'
      name: 'standard'
    }
    tenantId: subscription().tenantId
    enabledForTemplateDeployment: true
  }
}

resource uai 'Microsoft.ManagedIdentity/userAssignedIdentities@2023-01-31' = {
  name: uaiName
  location: location
}

// Key Vault Secrets User so the container app can read its secrets.
resource kvRole 'Microsoft.Authorization/roleAssignments@2022-04-01' = {
  name: guid(kv.id, uai.id, 'secretsUser')
  scope: kv
  properties: {
    roleDefinitionId: subscriptionResourceId('Microsoft.Authorization/roleDefinitions', 'a4417e6f-fecd-4de8-b567-7b0420556983')
    principalId: uai.properties.principalId
  }
}

resource env 'Microsoft.App/managedEnvironments@2023-05-01' = {
  name: envName
  location: location
  properties: {
    appLogsConfiguration: {
      destination: 'log-analytics'
      logAnalyticsConfiguration: {
        customerId: law.properties.customerId
        sharedKey: law.listKeys().primarySharedKey
      }
    }
    zoneRedundant: false
  }
}

resource app 'Microsoft.App/containerApps@2023-05-01' = {
  name: appName
  location: location
  identity: {
    type: 'UserAssigned'
    userAssignedIdentities: {
      '${uai.id}': {}
    }
  }
  properties: {
    managedEnvironmentId: env.id
    configuration: {
      ingress: {
        external: true
        targetPort: 8080
        transport: 'auto'
        traffic: [
          {
            latestRevision: true
            weight: 100
          }
        ]
      }
      secrets: [
        {
          name: 'database-url'
          value: 'postgres://cbadmin:${postgresAdminPassword}@${pg.properties.fullyQualifiedDomainName}:5432/companybrain?sslmode=require'
        }
        {
          name: 'llm-api-key'
          value: llmApiKey
        }
      ]
    }
    template: {
      containers: [
        {
          name: 'company-brain'
          image: imageName
          resources: {
            cpu: 1
            memory: '2Gi'
          }
          env: [
            {
              name: 'DATABASE_URL'
              secretRef: 'database-url'
            }
            {
              name: 'LLM_API_KEY'
              secretRef: 'llm-api-key'
            }
          ]
        }
      ]
      scale: {
        minReplicas: 1
        maxReplicas: 3
      }
    }
  }
}

@description('LLM API key passed to the container app.')
@secure()
param llmApiKey string

resource pg 'Microsoft.DBforPostgreSQL/flexibleServers@2023-03-01' = {
  name: pgName
  location: location
  sku: {
    name: postgresSkuName
    tier: 'GeneralPurpose'
  }
  properties: {
    version: '16'
    createMode: 'Default'
    administratorLogin: postgresAdminLogin
    administratorLoginPassword: postgresAdminPassword
    storage: {
      storageSizeGB: 128
    }
    highAvailability: {
      mode: 'Disabled'
    }
    network: {
      publicNetworkAccess: 'Enabled'
    }
  }

  // Allow-list the vector extension; per-database CREATE EXTENSION vector;
  // is still required (company-brain runs it at migrate time).
  resource extensions 'configurations' = {
    name: 'azure.extensions'
    properties: {
      value: 'VECTOR'
      source: 'user-override'
    }
  }
}

output appUrl string = 'https://${app.properties.configuration.ingress.fqdn}'
output postgresFqdn string = pg.properties.fullyQualifiedDomainName
output keyVaultName string = kv.name