#!/usr/bin/env python3
"""Warn about models this repo uses that their vendor has retired or soon will.

Reads the `model:` of every provider file in examples/, the init templates and
the integration tests, and looks each one up on the retirement pages OpenAI,
Anthropic and Google publish. The mock-run CI can't notice a retired model: the
init templates shipped one for ten months.

Prints GitHub warnings and exits 0, or 1 when a page can't be read or no longer
parses, so a changed page isn't mistaken for good news. A model its vendor has
dropped without listing it is not found.

    scripts/check-model-retirements.py [--days 60] [--summary FILE]
"""

import argparse
import datetime
import pathlib
import re
import subprocess
import sys
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
PAGES = {
    "OpenAI": "https://developers.openai.com/api/docs/deprecations.md",
    "Anthropic": "https://platform.claude.com/docs/en/about-claude/model-deprecations.md",
    "Google": "https://ai.google.dev/gemini-api/docs/deprecations.md.txt",
}
SEARCHED = ["examples", "arena/templates/builtin", "arena/integration-test"]
MODEL_LINE = re.compile(r"^\s*model:\s*[\"']?([A-Za-z0-9][\w.:/@-]*)")

# A mock calls no model, and Azure, Vertex and Bedrock keep their own dates.
NOT_VENDOR_API = re.compile(r"^\s*(type:\s*mock|platform:)\s*$", re.M)


def parse_date(text):
    for fmt in ("%b %d, %Y", "%B %d, %Y"):
        try:
            return datetime.datetime.strptime(text.strip(), fmt).date()
        except ValueError:
            pass
    return None


def ticks(text):
    return re.findall(r"`([^`]+)`", text)


def parse_openai(page):
    """Rows are | **date** | `models` | ... | `replacement` | ..."""
    for line in page.splitlines():
        cells = [c.strip() for c in line.strip().strip("|").split("|")]
        date = parse_date(cells[0].strip("*")) if len(cells) > 2 else None
        if date:
            replacement = next(iter(ticks(" ".join(cells[2:]))), "")
            for model in ticks(cells[1]):
                yield model, date, replacement


def parse_anthropic(page):
    """Past notices are | date | `model` | `replacement` |. The status table,
    | model | state | deprecated | retires |, also has models with no notice."""
    noticed = set()
    tables = [[c.strip() for c in line.strip().strip("|").split("|")] for line in page.splitlines()]
    for cells in tables:
        if len(cells) == 3 and parse_date(cells[0]) and ticks(cells[1]):
            model = ticks(cells[1])[0]
            noticed.add(model)
            yield model, parse_date(cells[0]), next(iter(ticks(cells[2])), "")
    for cells in tables:
        if len(cells) == 4 and cells[1] in ("Retired", "Deprecated") and parse_date(cells[3]):
            if cells[0] not in noticed:
                yield cells[0], parse_date(cells[3]), ""


def parse_google(page):
    """HTML tables: model, release date, shutdown date, replacement."""
    for row in re.findall(r"<tr>(.*?)</tr>", page, re.S):
        cells = re.findall(r"<t[hd]>(.*?)</t[hd]>", row, re.S)
        date = parse_date(cells[2]) if len(cells) > 2 else None
        if date:
            replacement = next(iter(ticks(cells[3])), "") if len(cells) > 3 else ""
            for model in ticks(cells[0]):
                yield model, date, replacement


PARSERS = {"OpenAI": parse_openai, "Anthropic": parse_anthropic, "Google": parse_google}


def fetch(url):
    request = urllib.request.Request(url, headers={"User-Agent": "Mozilla/5.0"})
    with urllib.request.urlopen(request, timeout=30) as response:
        return response.read().decode("utf-8", "replace")


def models_in_use():
    """Maps each model to the files that name it."""
    out = subprocess.run(["git", "-C", str(ROOT), "ls-files", *SEARCHED],
                         capture_output=True, text=True, check=True).stdout
    used = {}
    for name in out.splitlines():
        if not name.endswith((".yaml", ".yml", ".tmpl")):
            continue
        text = (ROOT / name).read_text()
        if NOT_VENDOR_API.search(text) and not name.endswith(".tmpl"):
            continue
        for number, line in enumerate(text.splitlines(), 1):
            if match := MODEL_LINE.match(line):
                used.setdefault(match[1], []).append((name, number))
    return used


def main():
    args = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    args.add_argument("--days", type=int, default=60, help="how far ahead to warn")
    args.add_argument("--summary", help="also append a Markdown table to this file")
    args = args.parse_args()

    retiring, unread = {}, []
    for vendor, url in PAGES.items():
        try:
            rows = list(PARSERS[vendor](fetch(url)))
        except OSError as err:
            rows, reason = [], str(err)
        else:
            reason = "no retirement dates found on it; has the page's format changed?"
        if not rows:
            unread.append(vendor)
            print(f"::warning::{vendor}'s retirement page could not be read ({url}): {reason}")
        for model, date, replacement in rows:
            retiring[model] = (date, replacement)

    today = datetime.date.today()
    found = []
    for model, places in models_in_use().items():
        date, replacement = retiring.get(model, (None, ""))
        if date and date <= today + datetime.timedelta(days=args.days):
            found.append((date, model, replacement, places))
    found.sort()

    rows = ["| Model | Retires | Replacement | Used in |", "|---|---|---|---|"]
    for date, model, replacement, places in found:
        when = f"was retired on {date}" if date <= today else f"retires on {date}"
        instead = f"; its vendor suggests {replacement}" if replacement else ""
        for name, number in places:
            print(f"::warning file={name},line={number}::{model} {when}{instead}")
        rows.append(f"| {model} | {date}{' (gone)' if date <= today else ''} | {replacement or '-'} | "
                    + ", ".join(name for name, _ in places) + " |")
    if not found and not unread:
        print(f"No model in use is retired or retires within {args.days} days.")
    if args.summary and found:
        with open(args.summary, "a", encoding="utf-8") as summary:
            summary.write("\n## Retired and retiring models\n\n" + "\n".join(rows) + "\n")
    return 1 if unread else 0


if __name__ == "__main__":
    sys.exit(main())
