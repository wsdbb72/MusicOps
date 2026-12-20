import importlib.util
import pathlib

import pytest


def _load():
    path = pathlib.Path(__file__).resolve().parents[1] / "packaging" / "bump_version.py"
    spec = importlib.util.spec_from_file_location("bump_version", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


@pytest.mark.parametrize(
    "current,expected",
    [
        ("1.0.98", "1.0.99"),
        ("1.0.99", "1.1.0"),
        ("1.1.99", "1.2.0"),
        ("1.99.99", "2.0.0"),
        ("1.0.105", "1.1.0"),
    ],
)
def test_next_version_carries_at_100(current, expected):
    module = _load()
    assert module.next_version(current) == expected


def test_explicit_minor_and_major_bumps():
    module = _load()
    assert module.bump_minor("1.0.106") == "1.1.0"
    assert module.bump_minor("1.1.5") == "1.2.0"
    assert module.bump_major("1.9.9") == "2.0.0"
    with pytest.raises(ValueError):
        module.parse_version("v1.0.0")
