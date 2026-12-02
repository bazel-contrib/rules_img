"""Base64 encoding of byte sequences.

Starlark has no bytes type, so bytes are passed around as lists of ints. Encoding
them as base64 lets binary values cross JSON (whose strings decode to UTF-8) intact.
"""

_ALPHABET = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"

def base64_encode(data):
    """Encodes a list of byte values as standard base64 with padding.

    Args:
        data: List of ints in [0, 255].

    Returns:
        The base64 string.
    """
    for b in data:
        if type(b) != "int" or b < 0 or b > 255:
            fail("base64_encode: {} is not a byte value".format(repr(b)))
    out = []
    for i in range(0, len(data), 3):
        n = len(data) - i
        v = data[i] << 16
        if n > 1:
            v |= data[i + 1] << 8
        if n > 2:
            v |= data[i + 2]
        out.append(_ALPHABET[(v >> 18) & 63])
        out.append(_ALPHABET[(v >> 12) & 63])
        out.append(_ALPHABET[(v >> 6) & 63] if n > 1 else "=")
        out.append(_ALPHABET[v & 63] if n > 2 else "=")
    return "".join(out)

def le32(value):
    """Returns the 4 little-endian bytes of an unsigned 32-bit int.

    Args:
        value: Int in [0, 2^32).

    Returns:
        List of 4 ints.
    """
    if value < 0 or value >= (1 << 32):
        fail("le32: {} does not fit in 32 bits".format(value))
    return [(value >> shift) & 0xff for shift in (0, 8, 16, 24)]
