# Secrets

Provider keys, relay keys, tokens, passwords and the keys that seal them.

## Blocks

- **A secret is in no answer, error, log, metric or recording.**
- **It is stored sealed, or only as a hash**, and is opened only where it is used.
- **It is sent only to the host it belongs to**, also after a redirect or a failover.
- **Replacing it works while requests run**, and the old one stops working when it should.
- **Its strength comes from a library.** No cryptography of our own.

## Noted

- A name or an id stands in for it wherever a person has to tell two apart.
