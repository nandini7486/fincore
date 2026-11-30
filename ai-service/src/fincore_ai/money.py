"""Minor units (paise) to decimal strings, never floats (same rule as the Go API)."""


def format_minor(minor: int) -> str:
    # Only exact integers: a float, Decimal or bool here would hide a rounding
    # or typing bug (PostgreSQL's sum(bigint) returns numeric, i.e. Decimal).
    if type(minor) is not int:
        raise TypeError(f"amount in minor units must be int, got {type(minor).__name__}")
    sign = "-" if minor < 0 else ""
    whole, frac = divmod(abs(minor), 100)
    return f"{sign}{whole}.{frac:02d}"
