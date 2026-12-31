from shop.prices import get_price


def shelf_label(sku):
    # The only store with shelves is in Berlin.
    return f"{sku}: {get_price(sku):.2f} EUR"
