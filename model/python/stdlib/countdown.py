"""Pure finite countdowns.

Absence is `None`; an armed budget is an `int` whose range the field declares. A configured
budget is positive; an armed budget stays positive between steps, and a step that expires it
clears or rearms the zero before it publishes the next state.
"""


def arm(configured: int | None) -> int | None:
    """Copies a present configuration into an armed budget, preserving absence."""
    return configured


def tick(remaining: int | None) -> int | None:
    """Subtracts one from a positive budget, preserving zero and absence."""
    if remaining is None or remaining == 0:
        return remaining
    return remaining - 1


def armed(remaining: int | None) -> bool:
    """Presence, including zero."""
    return remaining is not None


def expired(remaining: int | None) -> bool:
    """Armed zero; absence is not expired."""
    return remaining == 0


def within(remaining: int | None, configured: int | None) -> bool:
    """An armed budget is configured, positive and no larger than its configuration."""
    if remaining is None:
        return True
    if configured is None:
        return False
    return 0 < remaining <= configured


def descends(after: int | None, before: int | None) -> bool:
    """The step decremented the budget exactly as one tick does."""
    return after == tick(before)


def never_replenished(after: int | None, before: int | None) -> bool:
    """The budget did not grow; absence counts as zero."""
    return ticks_left(after) <= ticks_left(before)


def ticks_left(remaining: int | None) -> int:
    """The remaining ticks, zero when absent."""
    if remaining is None:
        return 0
    return remaining
