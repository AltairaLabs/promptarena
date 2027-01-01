from shop.cart import cart_total


def invoice(order):
    return {"order": order["id"], "due": cart_total(order["items"]), "currency": order["currency"]}
