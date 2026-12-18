"""Closure laws over any phased state."""

from enum import Enum
from typing import Protocol

from umpire import Outcome, Rejection


class Phased(Protocol):
    """State whose lifecycle is one phase; `closed` is entity-defined."""

    @property
    def phase(self) -> Enum: ...

    @property
    def closed(self) -> bool: ...


def terminal_remains[S: Phased](after: S, before: S) -> bool:
    """A step from a closed phase keeps that exact phase."""
    return not before.closed or after.phase == before.phase


def closed_rejects[S: Phased](
    after: S, before: S, outcome: Outcome, expected: Rejection
) -> bool:
    """A step from closure changes nothing and rejects with the entity's reason."""
    return not before.closed or (after == before and outcome == expected)
