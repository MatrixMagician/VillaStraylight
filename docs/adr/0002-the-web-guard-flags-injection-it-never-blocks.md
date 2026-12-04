---
status: accepted
---

# The web guard flags injection, it never blocks

Fetched web content passes through sanitize -> normalize -> classify -> fence
before reaching the model. The classifier is a heuristic rule matcher, and a
heuristic rule set has finite recall: a novel phrasing gets through. So a
detection annotates the response and the cleaned, fenced content is returned
regardless. The guard reduces and flags injection risk; it does not eliminate
it, and nothing in the product may claim otherwise.

## Considered options

**Block on detection**, rejected. Blocking claims more than the classifier
delivers: the operator would reasonably read "blocked" as "we stop this", while
the phrasings the classifier misses pass unblocked and unflagged. A flag the
operator can see is worth more than a block they will over-trust. Blocking also
makes every false positive a silently missing page.

**No guard at all, rely on the egress bound**, rejected. The bounded-outbound
limit is the backstop, but it is coarse; a visible per-fetch verdict is the
signal the operator reads.

## Consequences

A test enforces the honesty posture. It walks the directories and bans the
dishonest phrasings ("blocks", "prevents", "immune", "safe from") across
package copy and operator-facing text, so a future contributor cannot upgrade
the claim while the behaviour stays the same. Any change here has to change the
test on purpose.

This layer cannot close one known residual: the model may later emit a markdown
image whose URL carries exfiltrated data, and the operator's browser fetches
it, outside the inference container and past every egress control. That channel
is accepted and documented. It is not closed, and "we have an injection guard"
must not be read as saying it is.
