# The canonical protocol

Relay's own protocol: what a request, a response and a stream event mean, whatever model answers. Every vendor is translated to it and clients speak it directly, so review it as a published protocol.

## Blocks

- **It is documented in the same pull request**: what the field means, its values, what leaving it out means, how it looks in a stream, and an example. A client can be written from the page alone.
- **It means the same for several vendors.** What only one of them has goes into its extensions. No vendor's word or habit becomes ours.
- **What was released keeps its meaning.** An old client still works, and an old field gets no second meaning. A new kind gets a name of its own.
- **Whole and streamed say the same.** The events of a stream add up to the whole response.
- **What is unknown is not lost.** A reader meets a new kind or value without failing and without guessing.
- **It stands on its own.** It assumes no server, no database and no Go type behind it.
- **Every side is changed**: each adapter, the client library and the recorded examples.

## Noted

- A new field has its reason: what could not be said before.
- One way to say a thing.
