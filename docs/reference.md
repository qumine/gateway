# QuMine Gateway reference

Look up [Helm values](https://gateway.qumine.io/docs/values/), [chart defaults](https://gateway.qumine.io/downloads/values.yaml) or [command-line flags](flags.md). For a first installation, follow the [quickstart](quickstart.md).

The [latest stable release](https://github.com/qumine/gateway/releases/latest) is available as `ghcr.io/qumine/gateway:latest`. Install the matching chart from `oci://ghcr.io/qumine/charts/qumine-gateway`. See [how Helm selects an image](helm.md#choosing-a-release).

## Architecture

The platform team supplies a GatewayClass with controller `gateway.qumine.io/minecraft` and a Gateway with named listeners. A MinecraftRoute connects listeners to a Service in the route's namespace. Every replica watches routes and EndpointSlices. One elected replica reports conditions.

## Routing

[Look up MinecraftRoute fields and listener rules](routes.md), including namespace policy, exact and wildcard matches, conflicts and backend port selection.

## Data plane

[Java connections](connections.md#java) carry the original handshake to a ready endpoint. An unavailable route can answer pings, request a wake or [hold the player](hold.md).

Each replica shares [Java limits](flags.md#connections-and-shutdown) across listeners. A pending slot covers handshake reading, backend dialing and handshake replay, or the local reply and close. Forwarded sessions and admitted holds release the slot. Players waiting on the same route and endpoints share one slot per readiness probe. If no slot is available, the probe retries on the next tick. At capacity, Gateway closes new sockets before reading a hostname or requesting a wake. Existing sessions continue.

A supported join over a hold limit gets the normal retry message and can still request a wake. Status pings never request a wake. See [Helm configuration](helm.md) and [refusal metrics](monitoring.md).

## Simple Voice Chat data plane

[Voice limits](connections.md#voice) apply per listener and replica. Use the [bridge guide](voice.md) to add a shared UDP port.

## Bedrock data plane

[Bedrock signaling and media](connections.md#bedrock) must reach the same replica. See [native and cross-play routes](bedrock.md).

## Status and the Programmed acknowledgement

[Read route status](status.md) before draining a backend. Match each condition to the current generation and check endpoint readiness separately.

## Running it

Compare [release manifests and Helm](manifests.md), then review [upgrade and rollback steps](upgrades.md).

## Guarantees and limits

[Connection limits](connections.md) cover session lifetime, reloads and shutdown. [Replica leases](status.md#replica-readiness) govern new joins and route acknowledgements.

## Design notes

See the [architecture and protocol notes](maintainers/architecture.md) for implementation details.

## Develop

Use the [contributor guide](../CONTRIBUTING.md) to run local checks.
