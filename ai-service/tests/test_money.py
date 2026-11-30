from decimal import Decimal

import pytest

from fincore_ai.money import format_minor


@pytest.mark.parametrize(
    ("minor", "want"),
    [
        (0, "0.00"),
        (1, "0.01"),
        (99, "0.99"),
        (100, "1.00"),
        (3750, "37.50"),
        (-5, "-0.05"),
        (1_000_000_000, "10000000.00"),
        (9_223_372_036_854_775_807, "92233720368547758.07"),
    ],
)
def test_format_minor(minor: int, want: str) -> None:
    assert format_minor(minor) == want


@pytest.mark.parametrize("bad", [Decimal("3750"), 37.5, 3750.0, True, "3750"])
def test_format_minor_refuses_non_integers(bad: object) -> None:
    with pytest.raises(TypeError):
        format_minor(bad)  # type: ignore[arg-type]
