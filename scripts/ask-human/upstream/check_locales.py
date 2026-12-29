"""Check only the decision namespace in the shared and embedded catalogs."""
import json
from pathlib import Path
import re
import sys

CATALOGS = (Path('shared/locales'), Path('desktop-native/internal/i18n/locales'))
REQUIRED = {'en', 'zh', 'ja', 'ru'}
TOKEN = re.compile(r'\{\{( ?)(\w+)\1\}\}')


class Object(dict):
    def __init__(self, pairs):
        super().__init__()
        self.duplicates = set()
        for key, value in pairs:
            if key in self:
                self.duplicates.add(key)
            self[key] = value


def read(path):
    data = json.loads(path.read_text(encoding='utf-8'), object_pairs_hook=Object)
    if not isinstance(data, Object) or 'decision' in data.duplicates:
        raise ValueError('invalid catalog or duplicate decision')
    if 'decision' not in data:
        return None
    block = data['decision']
    if not isinstance(block, Object) or not block or block.duplicates:
        raise ValueError('invalid, empty or duplicate decision keys')
    for key, text in block.items():
        if not isinstance(text, str) or not text.strip():
            raise ValueError(f'decision.{key} needs nonempty text')
        if re.search(r'[{}]', TOKEN.sub('', text)):
            raise ValueError(f'decision.{key} malformed placeholder')
    return block


def placeholders(text):
    return sorted(match[2] for match in TOKEN.finditer(text))


def check(root):
    errors, fallback = [], []
    languages = REQUIRED.union(*(set(p.stem for p in (root / d).glob('*.json')) for d in CATALOGS))
    blocks = {}
    for lang in sorted(languages):
        copies = []
        for directory in CATALOGS:
            path = directory / f'{lang}.json'
            try:
                copies.append(read(root / path) if (root / path).exists() else None)
            except (OSError, ValueError) as error:
                errors.append(f'{path} {error}')
        if len(copies) != 2:
            continue
        if copies[0] != copies[1]:
            errors.append(f'{lang} decision mirror mismatch')
        elif copies[0] is None:
            if lang in REQUIRED:
                errors.append(f'{lang} missing decision')
            else:
                fallback.append(lang)
        else:
            blocks[lang] = copies[0]
    if 'en' in blocks:
        reference = blocks['en']
        if placeholders(reference.get('notificationBatch', '')) != ['count']:
            errors.append('en decision.notificationBatch requires {{count}}')
        for lang, block in blocks.items():
            for key in sorted(reference.keys() ^ block.keys()):
                errors.append(f'{lang} decision.{key} key mismatch')
            for key in sorted(reference.keys() & block.keys()):
                if placeholders(reference[key]) != placeholders(block[key]):
                    errors.append(f'{lang} decision.{key} placeholder mismatch')
    return errors, fallback


if __name__ == '__main__':
    errors, fallback = check(Path(__file__).resolve().parents[3])
    for lang in fallback:
        print(f'{lang} decision fallback to en')
    for error in errors:
        print(error, file=sys.stderr)
    sys.exit(int(bool(errors)))
