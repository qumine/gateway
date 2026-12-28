# Reporting a security concern

[Report a vulnerability privately on GitHub](https://github.com/qumine/gateway/security/advisories/new), or choose **Report a vulnerability** in the repository’s **Security** tab. Keep sensitive details out of public issues and pull requests.

## What to include

- The affected Gateway version or commit, your environment and what you expected.
- The impact, especially on route isolation, client privacy or the shared listener.
- A minimal example with a fake backend, example hostnames and synthetic data. Include the listener protocol, route conditions and number of replicas.

Remove player addresses, real hostnames, connection logs and Bedrock session details before sharing. If a credential has leaked, revoke it with its issuer and tell the maintainers what was affected, without sending the credential itself.

## Coordinating a fix

Maintainers can use a private advisory to track affected versions, coordinate a fix and agree on disclosure. Once disclosure is appropriate, they add the fixed release and any upgrade steps to the changelog.
