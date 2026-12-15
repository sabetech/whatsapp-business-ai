# Deploying to AWS

One service answers WhatsApp messages for every organization. On AWS it runs as:

- **ECS Fargate** (ARM64) in private subnets: the server, one copy by default.
- **Application Load Balancer** with an HTTPS certificate: the public entry point for Meta's webhook and `/api/chat`.
- **NAT gateway with a fixed Elastic IP**: every outgoing connection (to school databases, PocketBase, OpenRouter, WhatsApp) comes from this one address, so an organization can allow it through their database firewall.
- **SQS** queue with a dead-letter queue: messages wait here until a worker answers them. A message that fails 5 times moves to the dead-letter queue.
- **DynamoDB** table: the duplicate check, so each message is answered once even with several copies running.
- **Secrets Manager**: one secret holding every password, token and API key.
- **CloudWatch Logs**, plus optional email alarms.

Rough monthly cost at low traffic, eu-west-1: NAT gateway ~$35, load balancer ~$20, Fargate (0.25 vCPU, 0.5 GB) ~$8, the rest a few dollars. NAT data charges come on top.

## Before you start

- An AWS account, the AWS CLI logged in (`aws sts get-caller-identity`), Terraform 1.6+, and Docker.
- A hostname you control for the service, e.g. `assistant.example.com`.
- Your `orgs.json` (copy `orgs.example.json`). It holds no secrets. **Data source addresses must be reachable from AWS**: `http://127.0.0.1:8090` for PocketBase only works on the old server, so use PocketBase's public HTTPS URL.

## First deployment

1. **Settings.** In `deploy/terraform`, copy `terraform.tfvars.example` to `terraform.tfvars` and fill it in. `secret_keys` must list the shared secrets plus every `*_env` name in `orgs.json`.

2. **Certificate first.** Create the certificate and get its DNS record:

   ```sh
   cd deploy/terraform
   terraform init
   terraform apply -target=aws_acm_certificate.main
   terraform output certificate_validation_records
   ```

   Add the CNAME record it shows at your DNS provider.

3. **Everything else, except the service.** The service can't start without an image and secrets yet:

   ```sh
   terraform apply -target=aws_ecr_repository.main -target=aws_secretsmanager_secret.app -target=aws_eip.nat
   terraform output outbound_ip
   ```

   Send `outbound_ip` to each organization whose database the service connects to, so they can allow it.

4. **Secrets.** Write a local JSON file (never commit it) with one key per `secret_keys` entry, store it, then delete the file:

   ```sh
   aws secretsmanager put-secret-value \
     --secret-id "$(terraform output -raw secret_arn)" \
     --secret-string file://secrets.json
   rm secrets.json
   ```

5. **Image.** Commit your work, then from the repository root:

   ```sh
   deploy/push.sh
   ```

6. **Start it.** Use the tag `push.sh` printed:

   ```sh
   cd deploy/terraform
   terraform apply -var image_tag=<tag>
   ```

   This waits until the certificate is issued (step 2's DNS record), then starts the service.

7. **DNS.** Point your hostname at `terraform output load_balancer_dns_name` with a CNAME record. Check `https://<hostname>/health` answers `{"status":"ok"}`, and `https://<hostname>/health/datasource` shows every organization `ok`.

8. **Meta.** In the Meta app's WhatsApp webhook settings, set the callback URL to `terraform output webhook_url` and the verify token to the `WHATSAPP_VERIFY_TOKEN` you stored. Subscribe to `messages`. Every organization's number in the same Meta app now reaches this service.

## Updating

- **New code:** commit, run `deploy/push.sh`, then `terraform apply -var image_tag=<tag>`. The new copy starts and passes its health check before the old one stops. If it never becomes healthy, ECS rolls back automatically.
- **New or changed organization:** edit `orgs.json`, add any new secret names to `secret_keys` and their values to the secret (`put-secret-value` replaces the whole JSON, so include every key), then `terraform apply -var image_tag=<current tag>`.
- **Changed secret value only:** update the secret, then restart so it is read again: `aws ecs update-service --cluster opk-whatsapp-ai --service opk-whatsapp-ai --force-new-deployment`.

## Operating

- **Logs:** `aws logs tail /ecs/opk-whatsapp-ai --follow`.
- **Failed messages:** messages in the dead-letter queue (`terraform output dead_letter_queue_url`) failed 5 times. Read them in the SQS console to see which organization and sender. They are not retried automatically: the questions are probably stale by now.
- **More capacity:** raise `workers` (messages per copy at once) or `desired_count` (copies).
- **Fair sharing between organizations:** one organization may use at most `workers_per_org` workers at once (by default half of them), so a slow database or a burst of messages for one organization never holds them all. Its other messages wait their turn without holding a worker, while other organizations' messages carry on. A message waiting more than 5 minutes is handed out again by SQS; the duplicate check makes sure it is still answered only once.
- **An organization's data source is down:** only that organization is affected. Its users get "Sorry, I can't reach the records right now. Please try again in a little while." at once, and `/api/chat` answers 503 for it; every other organization carries on. The service checks each data source every 20 seconds, marks one unavailable after two failed checks, and back as soon as it answers. If a source is down when the service starts, the service starts anyway and keeps retrying it (every 5 seconds, slowing to once a minute). The logs say which organization; `/health/datasource` shows each one's status. Only configuration mistakes (bad `orgs.json`, a missing secret) stop the service from starting.

## Security notes

- Secrets live only in Secrets Manager. Terraform creates the secret empty and never sees the values; `orgs.json` and the task definition hold only variable names.
- The service runs as a non-root user with a read-only filesystem, in private subnets, reachable only through the load balancer.
- The task role can use only its own queue and table.
- The image holds only the compiled server: `.dockerignore` lets in nothing but Go source, so `.env`, `orgs.json` and client database dumps never enter it.
- Terraform state holds resource details (not secret values). For a team, keep it in an S3 bucket (see `versions.tf`).
