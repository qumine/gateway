# Reporting a security concern

Use [GitHub private vulnerability reporting](https://github.com/qumine/gateway/security/advisories/new) for QuMine Gateway once the repository is public. Sign in to GitHub and choose **Report a vulnerability** on the Security tab. Keep reports out of ordinary issues and pull requests.

While the repository is private, the public reporting form is unavailable. Maintainers with security access can create a draft advisory under **Security → Advisories**.

## What to include

- The affected QuMine Gateway version or commit, the environment and what you expected.
- The observed impact, especially on route isolation, client privacy and the behavior of the shared listener.
- A minimal example using synthetic data. Use a fake backend and example hostnames. Include listener protocol, route conditions and the number of replicas.

Remove player addresses, real hostnames, connection logs and Bedrock session details before sharing. If a credential has already been disclosed, revoke it through its issuer and tell the maintainer what was affected without sending the credential.

## Coordinating a fix

Maintainers can use a private advisory to track the affected versions, coordinate a fix and agree on disclosure. Reference the fixed release and any upgrade steps in the changelog once disclosure is appropriate.
