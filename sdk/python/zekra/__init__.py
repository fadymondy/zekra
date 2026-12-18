"""Zekra Python SDK: a thin, dependency-free client for the Zekra brain REST API.

    from zekra import Zekra
    z = Zekra("https://app.zekra.dev", token="cbt_...")
    z.retain("research", "Competitor X raised prices 20% in March.")
    for hit in z.recall("research", "competitor pricing")["results"]:
        print(hit["score"], hit["content"])

Python 3.9+, standard library only. See docs/sdk.md.
"""
from .client import Zekra, ZekraError

__all__ = ["Zekra", "ZekraError"]
__version__ = "0.1.0"
