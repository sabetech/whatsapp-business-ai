output "outbound_ip" {
  description = "Fixed IP address all outgoing traffic comes from. Organizations allow it through their database firewall."
  value       = aws_eip.nat.public_ip
}

output "load_balancer_dns_name" {
  description = "Point domain_name at this with a CNAME record."
  value       = aws_lb.main.dns_name
}

output "certificate_validation_records" {
  description = "Add these DNS records so AWS can issue the HTTPS certificate."
  value = [for o in aws_acm_certificate.main.domain_validation_options : {
    name  = o.resource_record_name
    type  = o.resource_record_type
    value = o.resource_record_value
  }]
}

output "webhook_url" {
  description = "Callback URL to enter in the Meta app's WhatsApp webhook settings."
  value       = "https://${var.domain_name}/webhook/whatsapp"
}

output "ecr_repository_url" {
  value = aws_ecr_repository.main.repository_url
}

output "secret_arn" {
  description = "Put the secret values here (one JSON key per secret_keys entry)."
  value       = aws_secretsmanager_secret.app.arn
}

output "dead_letter_queue_url" {
  value = aws_sqs_queue.dead_letter.url
}
