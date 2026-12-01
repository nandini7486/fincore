"""FinCore AI service (ADR 0011).

Advisory and read-only: it analyses payment data and never debits,
credits, approves, rejects or refunds. The Go service remains the only
authority on balances and payment state.
"""

__version__ = "0.1.0"
