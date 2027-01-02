# Counting and charging

Limits, budgets, prices and usage. Customers are held to these numbers and pay by them.

## Blocks

- **Held once, settled once.** Every request ends with its real use counted or its hold given back: answered, refused, failed over, cut off, or relay stopping.
- **What the provider did is counted**, also when the client never got the answer.
- **The same tokens are counted once.** A part that is already in a total is not added to it again, and each kind has its own price.
- **Unknown is not zero.** A missing count or price stays unknown, in the record and in every sum made from it.
- **The limit, the budget, the usage record and the client's answer say the same** about one request.
- **A limit holds when many requests come at once**, and across all relays. When it cannot be checked, the outcome is the one the description names.
- **Money is whole units**, rounded in one place.

## Noted

- A test gives the number it expects, worked out by hand.
