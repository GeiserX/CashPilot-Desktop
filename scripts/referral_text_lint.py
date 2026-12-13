"""Lint the catalog against the referral rule.

Where a provider has a referral link (referral.code and referral.signup_url),
every way to reach the provider that CashPilot shows must be that link: a plain
address beside it lets a new user sign up without the code, and the referral
earns nothing. There is no direct link beside the affiliate link, ever.

What is checked, for each provider with a referral link:

  - every string value in its service file, at any depth, except the paths in
    EXCLUDED below (each one says where it renders and why it is no way in);
  - every string of the provider in services/_i18n/*.yml (en.yml holds the
    English, keyed <slug>.<field>; each other file holds a translation).

How a string is checked:

  1. It is parsed as HTML (html.parser). Every href must equal the signup URL,
     byte for byte. The visible text is the text a reader sees: tags removed,
     nothing added in their place, entities decoded.
  2. From the visible text (and from every other attribute value) these are
     removed, each only as a whole address, not as part of a longer one: the
     signup URL, the signup URL without its scheme, our own docs URLs, and the
     provider's name standing alone ("Earn.fm" pays, not "Earn.fm/payouts").
  3. What is left must not contain, in any case, the provider's own domains
     (the registrable domains of its website, signup and dashboard hosts),
     "www.", "://", or "//" followed by a host. A local address
     ("http://127.0.0.1:4449") is allowed when its host parses as local and it
     has no user part.

Service files are found the way the web app finds them (app/catalog.py,
_load_from_disk): every *.yml and *.yaml under services/, at any depth, except
files and folders whose name starts with "_".

The same file runs in GeiserX/CashPilot (where the catalog is edited) and in
GeiserX/CashPilot-Desktop (which vendors services/). Keep the two copies equal.

    python scripts/referral_text_lint.py [services_dir]

Exit code 1 lists every violation. There is no allowlist: fix the content.
"""

from __future__ import annotations

import pathlib
import re
import sys
from collections.abc import Iterator
from html.parser import HTMLParser

import yaml

#: Characters that can sit inside an address: printable ASCII without
#: whitespace, quotes and brackets. Anything else ends one ("x.io에서", "(x.io)").
URL_CHARS = frozenset(chr(c) for c in range(0x21, 0x7F)) - set("<>\"'()[]{}")
#: Punctuation a sentence may put after an address: "see repocket.com."
SENTENCE_END = ".,;:!?"
#: Our own docs site: a guide link is not a way to sign up with the provider.
OWN_SITE = "https://geiserx.github.io/CashPilot/"
DOCS_URL = re.compile(re.escape(OWN_SITE) + r"(?:[A-Za-z0-9_-]+/)*(?:#[A-Za-z0-9_-]+)?")
#: A node's own local address ("http://127.0.0.1:14449") is not the provider's.
LOCAL_HOST = re.compile(
    r"^(localhost|127(\.\d+){3}|10(\.\d+){3}|192\.168(\.\d+){2}|172\.(1[6-9]|2\d|3[01])(\.\d+){2})$"
)
#: Second-level labels under which a registrable domain has three labels.
SECOND_LEVELS = {"co", "com", "net", "org", "gov", "edu", "ac"}

#: Service-file paths that are not checked. Each is shown, but not as a way to
#: reach the provider, or only when another field is empty.
EXCLUDED = {
    # What the container runs, never a link: app/compose_generator.py:243-256
    # writes them into the compose file. The image is a reference such as
    # "repocket/repocket:1.2"; a command may hold a pool address
    # ("stratum+ssl://xmr.kryptex.network:8029") the miner needs.
    "docker.image": "container config, not a link",
    "docker.command": "container config, not a link",
    "docker.entrypoint[]": "container config, not a link",
    # Installers and binaries the app downloads itself and checks against a
    # SHA-256 or a signature, never shown as links. Desktop-only fields, from its
    # catalog-overlay/: CashPilot-Desktop internal/runtime/native.go:343 fetches
    # native.binaries[].url, internal/macvm/guest.go:154-158 fetches
    # guest.macos.download inside the Secure VM.
    "native.binaries[].url": "a binary the app downloads, not a link",
    "guest.macos.download": "an installer the app downloads, not a link",
    # Operational config prefilled into a setup input as its value, such as
    # ProxyBase's API endpoint https://api.proxybase.xyz: app/static/js/app.js:3125-3126
    # and Desktop frontend/src/render/wizard.ts:145 put it in <input value="...">.
    "docker.env[].default": "an input's prefilled config value, not a link",
    # Backend-only notes, never shown: not in I18N_FIELDS, whose comment says so
    # (app/catalog.py:1543-1546), and read by nothing in app/static/js/app.js,
    # app/templates/ or Desktop frontend/src/render/.
    "collector.notes": "backend-only, never shown",
    "rating.notes.account_safety": "backend-only, never shown",
    "rating.notes.earnings_realism": "backend-only, never shown",
    "rating.notes.identity_checks": "backend-only, never shown",
    "rating.notes.longevity": "backend-only, never shown",
    "rating.notes.payout_record": "backend-only, never shown",
    "rating.notes.privacy": "backend-only, never shown",
    "rating.notes.payout_terms": "backend-only, never shown",
    "rating.notes.support": "backend-only, never shown",
    "rating.notes.terms_fit": "backend-only, never shown",
    "rating.notes.traffic_transparency": "backend-only, never shown",
    # The intake record of the terms a person read (services/_schema.yml:57-61),
    # read only by scripts/check_catalog_intake.py; nothing in app/ or Desktop
    # frontend/src/render/ shows it.
    "terms.url": "an intake record, never shown",
    # The page a daily reward is described on. Never shown: every ".source" the
    # web app renders is an obligation's, an auto-claim's, a risk's, a dev fee's
    # or a rating line's (app/static/js/app.js:1064, 1282, 1798, 3242, 5894), and
    # Desktop the same (frontend/src/render/reminders.ts:102, preflight.ts:97,
    # rating.ts:34).
    "daily_reward.source": "never shown",
    # Citations: the page a rating line is taken from, shown as a small
    # "source" link (app/static/js/app.js:5893-5894; Desktop
    # frontend/src/render/rating.ts:33-34).
    "rating.pros[].source": "a rating citation",
    "rating.cons[].source": "a rating citation",
    # The report an incident is taken from (app/templates/service_detail.html:128).
    "incidents[].source_url": "an incident citation",
}


def domain(host: str) -> str:
    """The registrable domain of a host: "app.repocket.com" -> "repocket.com"."""
    labels = host.lower().rstrip(".").split(".")
    if len(labels) >= 3 and labels[-2] in SECOND_LEVELS and len(labels[-1]) == 2:
        return ".".join(labels[-3:])
    return ".".join(labels[-2:])


def host_of(url: str) -> str:
    match = re.match(r"[a-z][a-z0-9+.-]*://([^/?#:@\s]+)", url.strip(), re.IGNORECASE)
    return match.group(1).lower() if match else ""


def provider_domains(service: dict) -> set[str]:
    urls = [
        service.get("website"),
        (service.get("referral") or {}).get("signup_url"),
        (service.get("cashout") or {}).get("dashboard_url"),
    ]
    return {domain(host) for host in (host_of(str(url or "")) for url in urls) if "." in host}


class _Parsed(HTMLParser):
    """A string as a reader sees it: its hrefs, other attribute values and text."""

    def __init__(self, text: str) -> None:
        super().__init__(convert_charrefs=True)
        self.hrefs: list[str] = []
        self.attributes: list[str] = []
        self.parts: list[str] = []
        self.feed(text)
        self.close()

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        for name, value in attrs:
            (self.hrefs if name == "href" else self.attributes).append(value or "")

    def handle_data(self, data: str) -> None:
        self.parts.append(data)

    @property
    def text(self) -> str:
        return "".join(self.parts)


def _ends(text: str, end: int) -> bool:
    """Whether an address ending at `end` ends there, sentence punctuation aside."""
    while end < len(text) and text[end] in SENTENCE_END:
        end += 1
    return end == len(text) or text[end] not in URL_CHARS


def _remove_whole(text: str, address: str) -> str:
    """Blank every occurrence of `address` that is a whole address, not part of one."""
    if not address:
        return text
    start = 0
    while (at := text.find(address, start)) >= 0:
        end = at + len(address)
        if (at == 0 or text[at - 1] not in URL_CHARS) and _ends(text, end):
            text = text[:at] + " " * len(address) + text[end:]
        start = end
    return text


def _remove_docs(text: str) -> str:
    for match in DOCS_URL.finditer(text):
        at, end = match.span()
        if (at == 0 or text[at - 1] not in URL_CHARS) and _ends(text, end):
            text = text[:at] + " " * (end - at) + text[end:]
    return text


def _span_at(text: str, at: int) -> tuple[int, int]:
    """The address-like run of characters around position `at`."""
    start, end = at, at
    while start > 0 and text[start - 1] in URL_CHARS:
        start -= 1
    while end < len(text) and text[end] in URL_CHARS:
        end += 1
    return start, end


def _leftovers(text: str, domains: set[str]) -> list[str]:
    """What still reaches the provider, or any site, once the allowed addresses are gone.

    Each address is reported once, however many rules it breaks.
    """
    low = text.lower()
    hits = [match.start() for root in sorted(domains) for match in re.finditer(re.escape(root), low)]
    hits += [match.start() for match in re.finditer(r"www\.", low)]
    for match in re.finditer(r"//", low):
        authority = ""
        for char in text[match.end() :]:
            if char not in URL_CHARS or char in "/?#":
                break
            authority += char
        authority = authority.rstrip(SENTENCE_END)
        scheme = match.start() > 0 and low[match.start() - 1] == ":"
        if not scheme and not re.match(r"[a-z0-9]", authority, re.IGNORECASE):
            continue
        # The host comes after any user part ("user@host"), before any port.
        host = authority.rpartition("@")[2]
        host = host.rsplit(":", 1)[0] if re.search(r":\d*$", host) else host
        if "@" not in authority and LOCAL_HOST.match(host.lower()):
            continue
        hits.append(match.start())
    spans = sorted({_span_at(text, at) for at in hits})
    return [f"names the address {text[start:end]!r}" for start, end in spans]


def check_text(where: str, text: str, signup: str, domains: set[str], name: str = "") -> list[str]:
    """The violations in one string."""
    parsed = _Parsed(text)
    found = [
        f"{where}: link href {href!r} is not the referral link {signup!r}" for href in parsed.hrefs if href != signup
    ]
    schemeless = re.sub(r"^https?://", "", signup)
    for shown in [parsed.text, *parsed.attributes]:
        for address in (signup, schemeless):
            shown = _remove_whole(shown, address)
        shown = _remove_docs(shown)
        # The provider's name ("Earn.fm") is its title on every card; written
        # alone, it names no new address.
        shown = _remove_whole(shown, name)
        found += [f"{where}: {problem}, not the referral link" for problem in _leftovers(shown, domains)]
    return found


def strings(value: object, path: str = "") -> Iterator[tuple[str, str]]:
    """(path, text) for every string in a service file, lists written as "[]"."""
    if isinstance(value, dict):
        for key, item in value.items():
            yield from strings(item, f"{path}.{key}" if path else str(key))
    elif isinstance(value, list):
        for item in value:
            yield from strings(item, f"{path}[]")
    elif isinstance(value, str):
        yield path, value


def checked_paths(service: dict) -> Iterator[tuple[str, str]]:
    """The strings of a service file that are checked: all but EXCLUDED.

    The website is shown as a link only where the dashboard URL is empty (the
    service name, app/static/js/app.js:3412) or the signup URL is
    (app/static/js/app.js:5077, 5831, 6167; app/templates/service_detail.html:149;
    Desktop frontend/src/render/catalog.ts:100, details.ts:168). A referral
    provider has a signup URL, so its website is checked when it has no
    dashboard URL.
    """
    has_dashboard = bool(str((service.get("cashout") or {}).get("dashboard_url") or "").strip())
    for path, text in strings(service):
        if path in EXCLUDED or (path == "website" and has_dashboard):
            continue
        yield path, text


def service_files(services_dir: pathlib.Path) -> Iterator[pathlib.Path]:
    for pattern in ("*.yml", "*.yaml"):
        for path in sorted(services_dir.rglob(pattern)):
            if not any(part.startswith("_") for part in path.relative_to(services_dir).parts):
                yield path


def load_services(services_dir: pathlib.Path) -> dict[str, tuple[pathlib.Path, dict]]:
    services = {}
    for path in service_files(services_dir):
        data = yaml.safe_load(path.read_text(encoding="utf-8"))
        if isinstance(data, dict) and data.get("slug"):
            services[str(data["slug"])] = (path, data)
    return services


def shown_strings(services_dir: pathlib.Path) -> Iterator[tuple[str, str, str]]:
    """(file, key, text) for every catalog string in every language."""
    for path in sorted((services_dir / "_i18n").glob("*.yml")):
        data = yaml.safe_load(path.read_text(encoding="utf-8")) or {}
        for key, value in data.items():
            text = value.get("text") if isinstance(value, dict) else value
            if isinstance(text, str):
                yield path.name, str(key), text


def referral_of(service: dict) -> tuple[str, set[str], str] | None:
    """(signup URL, provider domains, name) of a provider with a referral link, else None."""
    ref = service.get("referral") or {}
    signup, code = str(ref.get("signup_url") or "").strip(), str(ref.get("code") or "").strip()
    if not (signup and code):
        return None
    return signup, provider_domains(service), str(service.get("name") or "")


def check_service(where: str, service: dict) -> list[str]:
    """The violations in one service file; none for a provider without a referral link."""
    referral = referral_of(service)
    if referral is None:
        return []
    return [line for field, text in checked_paths(service) for line in check_text(f"{where} {field}", text, *referral)]


def lint(services_dir: pathlib.Path) -> tuple[list[str], int]:
    referral = {}
    found: list[str] = []
    checked = 0
    for slug, (path, service) in load_services(services_dir).items():
        if (ref := referral_of(service)) is None:
            continue
        referral[slug] = ref
        checked += sum(1 for _ in checked_paths(service))
        found += check_service(path.relative_to(services_dir).as_posix(), service)
    for file, key, text in shown_strings(services_dir):
        slug = key.split(".", 1)[0]
        if slug in referral:
            checked += 1
            found += check_text(f"_i18n/{file} {key}", text, *referral[slug])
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
