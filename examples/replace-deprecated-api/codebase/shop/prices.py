"""The prices of the shop."""

PRICES = {"tea": 4.0, "mug": 9.5}  # in EUR
RATES = {"EUR": 1.0, "USD": 1.1, "GBP": 0.85}


def get_price(sku):
    """Deprecated: it knows only EUR. Use quote."""
    return PRICES[sku]


def quote(sku, currency):
    """The price of one item, in a currency."""
    return round(PRICES[sku] * RATES[currency], 2)
