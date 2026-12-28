## ARM deployment for developers

The [`generate_dev_template.py`](./generate_dev_template.py) script generates an ARM template for deploying the Elastic
Agent with SSH access enabled to the VM. This script works both for the single subscription and management group
templates.

Usage:

```text
usage: generate_dev_template.py [-h]
                                [--template-type {single-account,organization-account}]
                                [--output-file OUTPUT_FILE] [--deploy]
                                [--resource-group RESOURCE_GROUP]
                                [--public-ssh-key PUBLIC_SSH_KEY]
                                [--artifact-server ARTIFACT_SERVER]
                                [--elastic-agent-version ELASTIC_AGENT_VERSION]
                                [--fleet-url FLEET_URL]
                                [--enrollment-token ENROLLMENT_TOKEN]

Deploy Azure resources for a single account

options:
  -h, --help            show this help message and exit
  --template-type {single-account,organization-account}
                        The type of template to use
  --output-file OUTPUT_FILE
                        The output file to write the modified template to
  --deploy              Perform deployment
  --resource-group RESOURCE_GROUP
                        The resource group to deploy to
  --public-ssh-key PUBLIC_SSH_KEY
                        SSH public key to use for the VMs
  --artifact-server ARTIFACT_SERVER
                        The URL of the artifact server
  --elastic-agent-version ELASTIC_AGENT_VERSION
                        The version of elastic-agent to install
  --fleet-url FLEET_URL
                        The fleet URL of elastic-agent
  --enrollment-token ENROLLMENT_TOKEN
                        The enrollment token of elastic-agent
```

Arguments are also read from the `dev-flags.conf` file in the same directory as the script. Write the arguments in the
file as you would pass them to the script. Notice that you need to properly quote arguments. Example:

```text
--artifact-server https://snapshots.elastic.co/8.12.0-t9e0i58r/downloads/beats/elastic-agent
--elastic-agent-version 8.12.0-SNAPSHOT
--fleet-url <fleet url>
--enrollment-token <enrollment token>
--public-ssh-key 'ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAACAQC3e38/Q26WUsyUVb4D7N1McL9QbrcamMfZw23+txivvP13QXzIEyvMjsqUpX0kqjg+C4OD7osfZ+wlVI3QFkomjDjjPMx/FYGUGk5ZKvKh9vXyxN2brYZq8C24lWQSpZbmvNF4+FueFx1eo6wMllLzmzzQ60LpeBhNhRiDPiLQKBotDn1mD6zymnhSANpS/+rWX5HVguSQgtEZP4vvxpKVxEM8hnT8V0PvWFfuNQpTf7zVpZtFvGTLoosvvGbQ27wiufHdF8vv9mF5cXhy02N4IaREcJEMu5wmQaD7zUcJ67aN4v7FTwkA6D3sppb7cJolUJJiOWh4kt7K03BEBYIM9g88lhHDFxwpUvMNWhwp/RHnu8/Ic3HL623W5EDcXxsjH1gsIpXtNuSaUP6G+c2k1zvmST7Oom6EXLT47hv9MXWcS7zY1YZtqVlboZiBRH5MfqwRPFHl6r04yqq1vithW/LeBweH8/q4iWaVYABda0Zmq8qFKKu/5VZStqbOt5wa0bIZrMn+dU6NUHlP6gOuM1yb7kbR2Y/x7AnHvNZ8YtcXDmoMjX93/7A+4Dr3qZd0FKtVoYqUspg0jOGH/Kj3sswp7oM98yJz5F/3/7VwSdzO/DzSGr9Of9BLCQHfcS6qJUZjsErPDqc0T7v7c+Dsz73t5zYq8uYovtUt6m3Anw== user@hostname'
--deploy
```

Executing the deployment with `--deploy` requires the `az` CLI to be installed and logged in to the correct
subscription.

The script is included the pre-commit pipelines so new dev templates will be generated each time a change is made to the
source templates.

## Workload Identity Issuer (WII) template for cloud connectors

[`ARM-for-cloud-connectors-wii.json`](./ARM-for-cloud-connectors-wii.json) lets Elastic agentless integrations read
Azure data without a client secret. It creates:

- A user-assigned managed identity, `ElasticCloudIdentity-<connector ID>`.
- A federated identity credential that trusts the Elastic WII issuer for one Elastic deployment or project.
- A Monitoring Reader role assignment for the identity on the subscription.

The role assignment is a subscription-level deployment, so the user who deploys the template needs Owner or User
Access Administrator on the subscription.

The template has no Elastic parameters in the portal form. It reads the Elastic values from the query string of its
own URL (`deployment().properties.templateLink`):

| Query parameter           | Values                                                            |
|---------------------------|-------------------------------------------------------------------|
| `elasticOrganizationId`   | Elastic Cloud organization ID, letters and digits only            |
| `elasticCloudProvider`    | `aws`, `azure`, or `gcp`                                          |
| `elasticCloudRegion`      | Elastic Cloud region, `us-east-1`; lowercase letters, digits, `-` |
| `elasticCloudEnvironment` | `production`, `staging`, or `qa`                                  |
| `elasticResourceType`     | `deployment` or `project`                                         |
| `elasticResourceId`       | Elastic deployment or project ID, letters and digits only         |

For a production Elastic Cloud Hosted deployment, the issuer is always the Elastic WII issuer in AWS `us-east-1`,
whatever `elasticCloudProvider` and `elasticCloudRegion` are. Until the agentless regional migration is complete,
Elastic runs the agent of each such deployment in AWS `us-east-1`, also when the deployment is hosted on Azure or GCP.
Remove this rule together with the same rule in
[`federated-identity-wii-aws.yml`](../cloudformation/federated-identity-wii-aws.yml) and the interim override in
cloud-iac-provisioner: https://github.com/elastic/ingest-dev/issues/10285

The package manifest puts the "Deploy to Azure" link in `iac_template_url`, with Kibana tokens for the values. The
template URL, with its query string, is URL-encoded after `/uri/`:

```text
https://portal.azure.com/#create/Microsoft.Template/uri/<URL-encoded template URL>

template URL:
https://elastic-cspm-cft.s3.eu-central-1.amazonaws.com/arm-federated-identity-wii-azure-<major.minor.0>.json?elasticOrganizationId=ORGANIZATION_ID&elasticCloudProvider=CLOUD_PROVIDER&elasticCloudRegion=CLOUD_REGION&elasticCloudEnvironment=CLOUD_ENVIRONMENT&elasticResourceType=RESOURCE_TYPE&elasticResourceId=RESOURCE_ID
```

The deployment fails with a message when a value is missing or not allowed, or when the template is deployed from
"Edit template" in the portal (the portal then sends no `templateLink`).

The portal cannot pre-fill parameters from a link, so the form shows the Elastic values nowhere before **Create**. This
is a deliberate trade-off for a one-click setup. The allowed values and characters keep the issuer under the Elastic
WII domains, so a crafted link can at most make the subscription trust a different Elastic organization. Open the link
only from your own Kibana. After the deployment, the outputs `Issuer` and `Subject`, and the federated credential of
the identity, show which Elastic resource the subscription trusts.

[`scripts/publish_cft.sh`](../../scripts/publish_cft.sh) uploads the template to the `elastic-cspm-cft` S3 bucket as
`arm-federated-identity-wii-azure-<major.minor.0>.json`. The portal downloads the template in the browser, so the
bucket must allow CORS for `https://portal.azure.com`.

The connector ID, and thus the identity name, is derived from the subscription, the resource group, the Elastic
organization, the environment, and the subject. A second deployment of the same link into the same resource group reuses the identity and the role
assignment, also when the portal gives the deployment a new name.

The first outputs are in the order of the Kibana fields. `TenantId` and `ClientId` go into the Kibana cloud connector.
`SubscriptionId` goes into the Subscription ID field of integrations that ask for one, such as `azure_metrics`. It is
the subscription selected in the portal form, the only one where the identity has the role. The other outputs are for
checks and cleanup: `ElasticCloudConnectorId` is the suffix of the identity name (`ElasticCloudIdentity-<ID>`),
`Issuer` and `Subject` show the trusted Elastic resource, and `RoleAssignmentId` is the role assignment to delete by
hand.

To test a change to the template, run [`test-arm-wii.sh`](./test-arm-wii.sh) with `az` logged in as Owner of a test
subscription. It deploys the template from a URL with the query string, checks the outputs, the role assignment, and
the error messages, and then deletes what it created.

> [!NOTE]
> Deleting the resource group does not delete the Monitoring Reader role assignment, because it is on the
> subscription. Delete it in **Access control (IAM)** of the subscription. The `RoleAssignmentId` output has its ID.
> The subscription-level deployment `ElasticCloudRoleAssignment-<connector ID>` also stays in **Deployments** of the
> subscription. It holds no resource, so you can delete it or leave it.
