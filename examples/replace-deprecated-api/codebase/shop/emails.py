from shop.cart import cart_total


def receipt_email(order):
    return f"Thank you! You paid {cart_total(order['items']):.2f} {order['currency']}."
