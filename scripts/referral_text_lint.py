"""Lint the catalog's shown text against the referral rule.

Where a provider has a referral link (referral.code and referral.signup_url),
every way to reach the provider that CashPilot shows must be that link: a plain
address beside it lets a new user sign up without the code, and the referral
earns nothing. The renderers enforce this on links' hrefs. This lint enforces it
on the words, in English and every translation, because link text and prose are
shown as written.

For each provider with a referral link, in every catalog string that is shown
(services/_i18n/en.yml holds every one in English, keyed <slug>.<field>, and each
other file in services/_i18n/ holds its translation):

  - every link's href is exactly the signup URL;
  - link text that reads as an address is the signup URL, with or without
    "https://";
  - no other text names an address on the provider's own domain, and no text
    holds any URL but the signup URL.

The same file runs in GeiserX/CashPilot (where the catalog is edited) and in
GeiserX/CashPilot-Desktop (which vendors services/). Keep the two copies equal.

    python scripts/referral_text_lint.py [services_dir]

Exit code 1 lists every violation; there is no allowlist. Fix the text instead.
"""

from __future__ import annotations

import html
import pathlib
import re
import sys
from collections.abc import Iterator

import yaml

#: An address with a scheme. It ends at a space, a quote, a bracket, "<" or a
#: character that is not printable ASCII ("app.x.io에서", "x.io）").
URL = re.compile(r"""\b[a-z][a-z0-9+.-]*://(?:(?![<>"'()\[\]{}])[\x21-\x7e])+""", re.IGNORECASE)
#: A bare host with an optional path, such as "app.repocket.com/signup". Not
#: part of a longer ASCII word, a URL or an email address; text in another script
#: may touch it ("app.x.io에서").
BARE = re.compile(
    r"""(?<![\w@./:-])((?:[a-z0-9-]+\.)+[a-z]{2,})(?![\w-])(/(?:(?![<>"'()\[\]{}])[\x21-\x7e])*)?""",
    re.IGNORECASE | re.ASCII,
)
ANCHOR = re.compile(r"<a\b([^>]*)>(.*?)</a\s*>", re.IGNORECASE | re.DOTALL)
HREF = re.compile(r"""\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>]+))""", re.IGNORECASE)
TAG = re.compile(r"<[^>]*>")
#: Punctuation a sentence puts after an address: "see repocket.com."
TRAILING = ".,;:!?"
#: Our own docs site: a guide link is not a way to sign up with the provider.
OWN_SITE = "https://geiserx.github.io/CashPilot/"
#: A node's own local address ("http://127.0.0.1:14449") is not the provider's.
LOCAL_HOST = re.compile(
    r"^(localhost|127(\.\d+){3}|10(\.\d+){3}|192\.168(\.\d+){2}|172\.(1[6-9]|2\d|3[01])(\.\d+){2})$"
)
#: Second-level labels under which a registrable domain has three labels.
SECOND_LEVELS = {"co", "com", "net", "org", "gov", "edu", "ac"}


def domain(host: str) -> str:
    """The registrable domain of a host: "app.repocket.com" -> "repocket.com"."""
    labels = host.lower().rstrip(".").split(".")
    if len(labels) >= 3 and labels[-2] in SECOND_LEVELS and len(labels[-1]) == 2:
        return ".".join(labels[-3:])
    return ".".join(labels[-2:])


def host_of(url: str) -> str:
    match = re.match(r"[a-z][a-z0-9+.-]*://([^/?#:@\s]+)", url, re.IGNORECASE)
    return match.group(1).lower() if match else ""


def addresses(text: str) -> Iterator[str]:
    """Every address in plain text: URLs, then bare hosts outside them."""
    rest = text
    for match in URL.finditer(text):
        yield match.group(0).rstrip(TRAILING)
        rest = rest.replace(match.group(0), " ")
    for match in BARE.finditer(rest):
        yield match.group(0).rstrip(TRAILING)


def is_address(text: str) -> bool:
    return any(True for _ in addresses(text))


def provider_domains(service: dict) -> set[str]:
    ref = service.get("referral") or {}
    urls = [
        service.get("website"),
        service.get("support_url"),
        ref.get("signup_url"),
        (service.get("cashout") or {}).get("dashboard_url"),
        (service.get("daily_reward") or {}).get("url"),
    ]
    return {domain(host) for host in (host_of(url or "") for url in urls) if host}


def check_text(where: str, text: str, signup: str, domains: set[str], name: str = "") -> list[str]:
    """The violations in one shown string."""
    found: list[str] = []
    schemeless = re.sub(r"^https?://", "", signup)
    allowed = {signup, schemeless}
    for match in ANCHOR.finditer(text):
        attributes, label = match.group(1), html.unescape(TAG.sub("", match.group(2))).strip()
        href_match = HREF.search(attributes)
        href = html.unescape(next(g for g in href_match.groups() if g is not None)) if href_match else ""
        if href != signup:
            found.append(f"{where}: link href {href!r} is not the referral link {signup!r}")
        if is_address(label) and label not in allowed:
            found.append(f"{where}: link text {label!r} reads as an address but is not the referral link")
    # The words a reader sees, inside links and out; hrefs are checked above.
    words = html.unescape(TAG.sub(" ", text))
    # The provider's own name ("Earn.fm", "Vast.ai") is its title on every card,
    # so writing it again names no new address. Only the name exactly as written.
    if name:
        words = words.replace(name, " ")
    for address in addresses(words):
        if address in allowed:
            continue
        if "://" in address:
            if address.startswith(OWN_SITE) or LOCAL_HOST.match(host_of(address)):
                continue
            found.append(f"{where}: {address!r} is a URL other than the referral link")
        elif domain(address.split("/", 1)[0]) in domains:
            found.append(f"{where}: {address!r} names the provider's own address, not the referral link")
    return found


def load_services(services_dir: pathlib.Path) -> dict[str, dict]:
    services = {}
    for path in sorted(services_dir.glob("*/*.yml")):
        if path.parent.name.startswith("_"):
            continue
        data = yaml.safe_load(path.read_text(encoding="utf-8"))
        if isinstance(data, dict) and data.get("slug"):
            services[data["slug"]] = data
    return services


def shown_strings(services_dir: pathlib.Path) -> Iterator[tuple[str, str, str]]:
    """(file, key, text) for every catalog string in every language."""
    for path in sorted((services_dir / "_i18n").glob("*.yml")):
        data = yaml.safe_load(path.read_text(encoding="utf-8")) or {}
        for key, value in data.items():
            text = value.get("text") if isinstance(value, dict) else value
            if isinstance(text, str):
                yield path.name, str(key), text


def lint(services_dir: pathlib.Path) -> tuple[list[str], int]:
    services = load_services(services_dir)
    referral = {}
    for slug, service in services.items():
        ref = service.get("referral") or {}
        signup, code = str(ref.get("signup_url") or "").strip(), str(ref.get("code") or "").strip()
        if signup and code:
            referral[slug] = (signup, provider_domains(service), str(service.get("name") or ""))
    found: list[str] = []
    checked = 0
    for name, key, text in shown_strings(services_dir):
        slug = key.split(".", 1)[0]
        if slug not in referral:
            continue
        checked += 1
        signup, domains, title = referral[slug]
        found += check_text(f"{name} {key}", text, signup, domains, title)
    return found, checked


def main(argv: list[str]) -> int:
    root = pathlib.Path(__file__).resolve().parents[1]
    services_dir = pathlib.Path(argv[0]) if argv else root / "services"
    found, checked = lint(services_dir)
    for line in found:
        print(line)
    print(f"referral text lint: {checked} strings of referral providers checked, {len(found)} violations")
    if checked == 0:
        print("referral text lint: read no strings; the catalog path is wrong")
        return 1
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
