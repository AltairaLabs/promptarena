from shop.prices import get_price


def cart_total(items):
    return sum(get_price(item["sku"]) * item["count"] for item in items)
