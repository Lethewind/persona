#!/usr/bin/env python3
"""Synthetic icon validation, provenance and old-hub packaging regression tests."""
import copy
import hashlib
import importlib.util
import io
import json
import pathlib
import shutil
import struct
import subprocess
import sys
import tarfile
import tempfile
import unittest
from unittest import mock
import zlib

REPO = pathlib.Path(__file__).resolve().parent.parent.parent
sys.path.insert(0, str(REPO / "scripts"))
import host_bash  # noqa: E402
spec = importlib.util.spec_from_file_location('manifest', REPO / 'scripts/extensions/manifest.py')
manifest = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manifest)
icons = manifest.icons


def png_chunk(kind, data):
    return struct.pack('>I', len(data)) + kind + data + struct.pack('>I', zlib.crc32(kind + data))


def png_from_chunks(chunks):
    return b'\x89PNG\r\n\x1a\n' + b''.join(png_chunk(kind, data) for kind, data in chunks)


def png(width=256, height=256):
    header = struct.pack('>IIBBBBB', width, height, 8, 6, 0, 0, 0)
    pixels = (b'\0' + b'\0\0\0\xff' * width) * height
    return png_from_chunks([(b'IHDR', header), (b'IDAT', zlib.compress(pixels)), (b'IEND', b'')])


def indexed_png(width=256, height=256, depth=8, plte=b'\x00\x00\x00\xff\xff\xff', extra_chunks=None):
    header = struct.pack('>IIBBBBB', width, height, depth, 3, 0, 0, 0)
    row_bytes = (width * depth + 7) // 8
    pixels = (b'\0' + b'\0' * row_bytes) * height
    compressed = zlib.compress(pixels)
    if extra_chunks is not None:
        return png_from_chunks([(b'IHDR', header)] + list(extra_chunks(compressed)) + [(b'IEND', b'')])
    chunks = [(b'IHDR', header)]
    if plte is not None:
        chunks.append((b'PLTE', plte))
    chunks.append((b'IDAT', compressed))
    chunks.append((b'IEND', b''))
    return png_from_chunks(chunks)


def svg(content='', dimensions='viewBox="0 0 256 256"'):
    return ('<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" %s>%s</svg>' % (dimensions, content)).encode()


class IconTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = pathlib.Path(self.tmp.name)
        self.ext = self.root / 'extensions/example'
        (self.ext / 'assets').mkdir(parents=True)
        self.source = {'id': 'example', 'name': 'Example', 'version': '0.1.0', 'tags': ['demo'], 'icon': 'assets/icon.png'}
        (self.ext / 'assets/icon.png').write_bytes(png())
        (self.ext / 'assets/LICENSE').write_text('Synthetic icon fixture license. No upstream artwork.')
        (self.ext / manifest.NEW).write_text(json.dumps(self.source))

    def test_png_and_svg_dimensions(self):
        self.assertEqual(icons.validate_image(png(), 'assets/icon.png'), (256, 256))
        self.assertEqual(icons.validate_image(svg('<path d="M0 0h256v256H0z"/>'), 'assets/icon.svg'), (256, 256))
        self.assertEqual(icons.validate_image(svg(dimensions='width="32px" height="32px"'), 'assets/icon.svg'), (32, 32))
        self.assertEqual(icons.validate_image(svg('<defs><linearGradient id="fill"><stop offset="0"/></linearGradient></defs><path fill="url(#fill)" d="M0 0"/>'), 'assets/icon.svg'), (256, 256))

    def test_invalid_and_oversized_pngs(self):
        for data in (b'PNG', png(128, 128), png(256, 512), png()[:-1], png() + b'junk', png()[:40] + b'bad', b'x' * (icons.MAX_BYTES + 1)):
            with self.subTest(length=len(data)), self.assertRaises(ValueError):
                icons.validate_image(data, 'assets/icon.png')

    def test_unsafe_svg_is_rejected(self):
        values = [
            svg('<script>alert(1)</script>'), svg('<foreignObject/>'), svg('<image href="https://example.com/icon.png"/>'),
            svg('<use href="https://example.com/icon.svg#x"/>'), svg('<use href="data:image/svg+xml,x"/>'),
            svg('<path onload="alert(1)"/>'), svg('<path fill="url(https://example.com/x)"/>'),
            svg('<path style="fill:u\\72l(https://example.com/x)"/>'), svg('<style>@import "https://example.com/x";</style>'),
            svg('<path xml:base="https://example.com/"/>'), svg('<path xmlns:x="https://example.com/ns" x:href="#x"/>'),
            b'<!DOCTYPE svg [<!ENTITY x "bad">]>' + svg('&x;'), b'<?unsafe?>' + svg(),
            svg(dimensions='viewBox="0 0 256 128"'), svg(dimensions='width="100%" height="100%"'),
            svg(dimensions='viewBox="0 0 nan nan"'), svg(dimensions=''),
            ('<!DOCTYPE svg [<!ENTITY x "bad">]>' + svg('&x;').decode()).encode('utf-16'),
        ]
        for data in values:
            with self.subTest(data=data[:100]), self.assertRaises(ValueError):
                icons.validate_image(data, 'assets/icon.svg')

    def test_svg_use_cycles_and_billion_laughs_are_rejected(self):
        # Legitimate <use> reuse (nested groups, xlink:href, and dual href+xlink:href) is allowed.
        legit = svg(
            '<defs>'
            '<symbol id="dot"><circle r="4"/></symbol>'
            '<g id="pair"><use href="#dot"/><use xlink:href="#dot"/></g>'
            '</defs>'
            '<use href="#pair" xlink:href="#pair"/>'
            '<use href="#pair" x="16"/>'
        )
        self.assertEqual(icons.validate_image(legit, 'assets/icon.svg'), (256, 256))

        # Direct self-loop, ancestor loop, mutual cycle (referenced and in <defs>), and root cycle.
        cycles = [
            svg('<use id="a" href="#a"/>'),
            svg('<use id="a" xlink:href="#a"/>'),
            svg('<g id="a"><use href="#a"/></g>'),
            svg('<defs><g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g></defs><use href="#a"/>'),
            svg('<defs><g id="a"><use href="#b"/></g><g id="b"><use href="#a"/></g></defs>'),
            svg('<use href="#root"/>', dimensions='id="root" viewBox="0 0 256 256"'),
        ]
        for data in cycles:
            with self.subTest(cycle=data[:120]), self.assertRaisesRegex(ValueError, 'cyclic <use>'):
                icons.validate_image(data, 'assets/icon.svg')

        # Exponential <use> fan-out (SVG Billion Laughs): tiny XML expanding past MAX_SVG_EXPANDED_ELEMENTS.
        layers = ['<g id="l0">' + '<path d="M0 0"/>' * 4 + '</g>']
        for i in range(1, 7):
            layers.append('<g id="l%d">%s</g>' % (i, ('<use href="#l%d"/>' % (i - 1)) * 4))
        bomb = svg('<defs>%s</defs><use href="#l6"/>' % ''.join(layers))
        self.assertLess(len(bomb), 2048)
        with self.assertRaisesRegex(ValueError, 'expansion'):
            icons.validate_image(bomb, 'assets/icon.svg')

        # Non-cyclic <use> chain whose expanded nesting depth exceeds MAX_SVG_DEPTH.
        chain = ['<g id="d0"><path d="M0 0"/></g>']
        for i in range(1, icons.MAX_SVG_DEPTH):
            chain.append('<g id="d%d"><use href="#d%d"/></g>' % (i, i - 1))
        deep_use = svg('<defs>%s</defs><use href="#d%d"/>' % (''.join(chain), icons.MAX_SVG_DEPTH - 1))
        with self.assertRaisesRegex(ValueError, 'depth'):
            icons.validate_image(deep_use, 'assets/icon.svg')

    def test_svg_element_count_and_depth_limits(self):
        # Root <svg> plus (MAX_SVG_ELEMENTS - 1) children is at the exact limit.
        at_limit = svg('<path d="M0 0"/>' * (icons.MAX_SVG_ELEMENTS - 1))
        self.assertEqual(icons.validate_image(at_limit, 'assets/icon.svg'), (256, 256))
        over_limit = svg('<path d="M0 0"/>' * icons.MAX_SVG_ELEMENTS)
        with self.assertRaisesRegex(ValueError, 'element count'):
            icons.validate_image(over_limit, 'assets/icon.svg')

        # Root <svg> has depth 1; nesting (MAX_SVG_DEPTH - 1) <g> elements reaches MAX_SVG_DEPTH.
        nested_ok = '<g>' * (icons.MAX_SVG_DEPTH - 1) + '</g>' * (icons.MAX_SVG_DEPTH - 1)
        self.assertEqual(icons.validate_image(svg(nested_ok), 'assets/icon.svg'), (256, 256))
        nested_bad = '<g>' * icons.MAX_SVG_DEPTH + '</g>' * icons.MAX_SVG_DEPTH
        with self.assertRaisesRegex(ValueError, 'depth'):
            icons.validate_image(svg(nested_bad), 'assets/icon.svg')

        # Deeply nested XML beyond Python's default recursion limit fails cleanly with ValueError.
        very_deep = '<g>' * 1200 + '</g>' * 1200
        with self.assertRaisesRegex(ValueError, 'depth'):
            icons.validate_image(svg(very_deep), 'assets/icon.svg')

    def test_svg_attribute_case_and_url_obfuscation_boundaries(self):
        # Legitimate local url(...) forms with matching quotes or ASCII spacing remain accepted.
        valid_urls = svg(
            '<defs><linearGradient id="g"><stop offset="0"/></linearGradient></defs>'
            '<path fill="url(#g)" d="M0 0"/>'
            '<path fill="url(\'#g\')" d="M0 0"/>'
            '<path style="fill: url( &quot;#g&quot; )" d="M0 0"/>'
        )
        self.assertEqual(icons.validate_image(valid_urls, 'assets/icon.svg'), (256, 256))

        # Case-variant active/href attributes and whitespace/control-char obfuscated URLs/tokens.
        bad_svgs = [
            svg('<path SRC="evil.js"/>'),
            svg('<path Src="/evil"/>'),
            svg('<path BASE="/evil"/>'),
            svg('<path Base="/evil"/>'),
            svg('<path ONLOAD="alert(1)"/>'),
            svg('<path OnClick="alert(1)"/>'),
            svg('<use HREF="#a"/>'),
            svg('<use Href="#a"/>'),
            svg('<use HREF="evil.svg"/>'),
            svg('<path style="fill: url&#x09;(#a)"/>'),
            svg('<path style="fill: u&#x09;rl(#a)"/>'),
            svg('<path style="fill: url(\'#a&quot;)"/>'),
            svg('<path style="fill: url(&#x85;#a)"/>'),
            svg('<path style="fill: url(\u00a0#a)"/>'),
            svg('<path style="width: expr&#x0a;ession(1)"/>'),
            svg('<path style="fill: java&#x09;script:alert(1)"/>'),
            svg('<path style="fill: url(java&#x0a;script:alert(1))"/>'),
        ]
        for data in bad_svgs:
            with self.subTest(data=data[:120]), self.assertRaises(ValueError):
                icons.validate_image(data, 'assets/icon.svg')

    def test_png_plte_and_idat_structural_integrity(self):
        # Valid indexed-color PNGs (8-bit and 1-bit) and consecutive multi-IDAT PNGs pass.
        self.assertEqual(icons.validate_image(indexed_png(depth=8), 'assets/icon.png'), (256, 256))
        self.assertEqual(icons.validate_image(indexed_png(depth=1, plte=b'\x00\x00\x00\xff\xff\xff'), 'assets/icon.png'), (256, 256))

        split_ok = indexed_png(extra_chunks=lambda c: [
            (b'PLTE', b'\x00\x00\x00\xff\xff\xff'),
            (b'IDAT', c[:len(c) // 2]),
            (b'IDAT', c[len(c) // 2:]),
            (b'tEXt', b'Comment\0ok'),
        ])
        self.assertEqual(icons.validate_image(split_ok, 'assets/icon.png'), (256, 256))

        # Truecolor PNG with optional valid PLTE before IDAT passes, but PLTE after IDAT fails.
        rgb_header = struct.pack('>IIBBBBB', 256, 256, 8, 2, 0, 0, 0)
        rgb_pixels = zlib.compress((b'\0' + b'\0\0\0' * 256) * 256)
        rgb_with_plte = png_from_chunks([(b'IHDR', rgb_header), (b'PLTE', b'\x00\x00\x00'), (b'IDAT', rgb_pixels), (b'IEND', b'')])
        self.assertEqual(icons.validate_image(rgb_with_plte, 'assets/icon.png'), (256, 256))
        rgb_plte_after_idat = png_from_chunks([(b'IHDR', rgb_header), (b'IDAT', rgb_pixels), (b'PLTE', b'\x00\x00\x00'), (b'IEND', b'')])
        with self.assertRaisesRegex(ValueError, 'palette placement'):
            icons.validate_image(rgb_plte_after_idat, 'assets/icon.png')

        # Missing PLTE for indexed-color PNG.
        with self.assertRaisesRegex(ValueError, 'PLTE'):
            icons.validate_image(indexed_png(plte=None), 'assets/icon.png')

        # PLTE after IDAT.
        plte_after_idat = indexed_png(extra_chunks=lambda c: [
            (b'IDAT', c),
            (b'PLTE', b'\x00\x00\x00\xff\xff\xff'),
        ])
        with self.assertRaisesRegex(ValueError, 'PLTE'):
            icons.validate_image(plte_after_idat, 'assets/icon.png')

        # Duplicate PLTE before IDAT.
        dup_plte = indexed_png(extra_chunks=lambda c: [
            (b'PLTE', b'\x00\x00\x00'),
            (b'PLTE', b'\xff\xff\xff'),
            (b'IDAT', c),
        ])
        with self.assertRaisesRegex(ValueError, 'palette'):
            icons.validate_image(dup_plte, 'assets/icon.png')

        # Invalid PLTE lengths: empty, non-multiple of 3, > 768 bytes, and > 2**depth entries.
        for label, bad in (
            ('empty', indexed_png(plte=b'')),
            ('non-multiple-of-3', indexed_png(plte=b'\x00' * 5)),
            ('over-768', indexed_png(plte=b'\x00' * 771)),
            ('over-depth-entries', indexed_png(depth=1, plte=b'\x00' * 9)),
        ):
            with self.subTest(case=label), self.assertRaisesRegex(ValueError, 'palette'):
                icons.validate_image(bad, 'assets/icon.png')

        # Grayscale PNG must not contain PLTE.
        gray_header = struct.pack('>IIBBBBB', 256, 256, 8, 0, 0, 0, 0)
        gray_pixels = zlib.compress((b'\0' + b'\0' * 256) * 256)
        gray_with_plte = png_from_chunks([(b'IHDR', gray_header), (b'PLTE', b'\x00\x00\x00'), (b'IDAT', gray_pixels), (b'IEND', b'')])
        with self.assertRaisesRegex(ValueError, 'palette'):
            icons.validate_image(gray_with_plte, 'assets/icon.png')

        # Non-consecutive IDAT chunks separated by an ancillary chunk.
        non_contig = indexed_png(extra_chunks=lambda c: [
            (b'PLTE', b'\x00\x00\x00\xff\xff\xff'),
            (b'IDAT', c[:len(c) // 2]),
            (b'tEXt', b'Comment\0gap'),
            (b'IDAT', c[len(c) // 2:]),
        ])
        with self.assertRaisesRegex(ValueError, 'consecutive'):
            icons.validate_image(non_contig, 'assets/icon.png')

    def test_validate_icon_reads_bounded_stream_without_stat_toctou(self):
        # Empty and oversized files are rejected directly.
        (self.ext / 'assets/empty.png').write_bytes(b'')
        with self.assertRaisesRegex(ValueError, 'nonempty'):
            icons.validate_icon(self.ext, 'assets/empty.png')

        (self.ext / 'assets/huge.png').write_bytes(b'x' * (icons.MAX_BYTES + 1))
        with self.assertRaisesRegex(ValueError, '2 MiB'):
            icons.validate_icon(self.ext, 'assets/huge.png')

        # Even if the underlying file grew past MAX_BYTES after opening (TOCTOU),
        # validate_icon reads at most MAX_BYTES + 1 bytes and rejects without unbounded read().
        read_sizes = []

        class GrowingStream(io.BytesIO):
            def read(self, size=-1):
                read_sizes.append(size)
                return super().read(size)

        oversized_stream = GrowingStream(b'\x89PNG' + b'0' * (icons.MAX_BYTES + 4096))
        target = self.ext / 'assets/icon.png'
        real_open = pathlib.Path.open

        def fake_open(path_self, mode='r', *args, **kwargs):
            if path_self == target and mode == 'rb':
                return oversized_stream
            return real_open(path_self, mode, *args, **kwargs)

        with mock.patch.object(pathlib.Path, 'open', autospec=True, side_effect=fake_open):
            with self.assertRaisesRegex(ValueError, '2 MiB'):
                icons.validate_icon(self.ext, 'assets/icon.png')
        self.assertEqual(read_sizes, [icons.MAX_BYTES + 1])

    def test_paths_and_symlinks(self):
        for path in (None, '', '/assets/icon.png', 'assets/../icon.png', 'assets//icon.png', 'assets/./icon.png', 'looks/icon.png', 'assets\\icon.png', 'assets/icon.gif'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                icons.validate_icon(self.ext, path)
        (self.ext / 'assets/link.png').symlink_to('icon.png')
        (self.ext / 'assets/sub').symlink_to(self.ext / 'assets', target_is_directory=True)
        for path in ('assets/link.png', 'assets/sub/icon.png', 'assets/missing.png'):
            with self.subTest(path=path), self.assertRaises(ValueError):
                icons.validate_icon(self.ext, path)
        with mock.patch.object(manifest, 'ROOT', str(self.root)):
            self.assertEqual(manifest.check_files('example', self.source), [])
            self.assertTrue(manifest.check_files('example', {**self.source, 'icon': 'assets/link.png'}))
            self.assertEqual(manifest.icon('example'), 'assets/icon.png')

    def registry(self):
        return {'schema_version': 1, 'sources': {'synthetic': {
            'repository': 'https://example.com/artwork', 'revision': 'synthetic-revision', 'license': 'CC0-1.0',
            'license_url': 'https://example.com/license', 'license_file': 'assets/LICENSE', 'attribution': 'Synthetic fixture',
        }}, 'icons': {'example': {**icons.validate_icon(self.ext, self.source['icon']), 'source_id': 'synthetic',
            'source_url': 'https://example.com/artwork/icon.png', 'trademark_owner': 'Synthetic fixture', 'usage': 'Test only'}}}

    def test_registry_matches_bytes_and_inventory(self):
        registry = self.registry()
        file = self.root / 'icon-sources.json'
        file.write_text(json.dumps(registry))
        icons.validate_registry(self.root, [self.source])
        for key, value in (('sha256', '0' * 64), ('width', 512), ('height', True), ('source_id', 'missing'), ('path', 'assets/other.png'), ('format', 'svg')):
            bad = copy.deepcopy(registry)
            bad['icons']['example'][key] = value
            file.write_text(json.dumps(bad))
            with self.subTest(key=key), self.assertRaises(ValueError):
                icons.validate_registry(self.root, [self.source])
        file.write_text(json.dumps(registry))
        (self.ext / 'assets/LICENSE').unlink()
        with self.assertRaises(ValueError):
            icons.validate_registry(self.root, [self.source])
        file.unlink()
        with self.assertRaises(ValueError):
            icons.validate_registry(self.root, [self.source])
        icons.validate_registry(self.root, [{k: v for k, v in self.source.items() if k != 'icon'}])

    def test_registry_enforces_official_icon_size_budget(self):
        # A valid square PNG larger than MAX_OFFICIAL_ICON_BYTES passes standalone validate_icon
        # (runtime protocol ceiling is MAX_BYTES = 2 MiB) but is refused by validate_registry.
        header = struct.pack('>IIBBBBB', 256, 256, 8, 6, 0, 0, 0)
        pixels = (b'\0' + b'\0\0\0\xff' * 256) * 256
        padding = b'a' * (icons.MAX_OFFICIAL_ICON_BYTES + 128)
        bloated = png_from_chunks([
            (b'IHDR', header),
            (b'tEXt', b'Comment\0' + padding),
            (b'IDAT', zlib.compress(pixels)),
            (b'IEND', b''),
        ])
        self.assertGreater(len(bloated), icons.MAX_OFFICIAL_ICON_BYTES)
        self.assertLessEqual(len(bloated), icons.MAX_BYTES)
        (self.ext / 'assets/icon.png').write_bytes(bloated)
        self.assertEqual(icons.validate_icon(self.ext, 'assets/icon.png')['width'], 256)
        registry = self.registry()
        (self.root / 'icon-sources.json').write_text(json.dumps(registry))
        with self.assertRaisesRegex(ValueError, 'budget'):
            icons.validate_registry(self.root, [self.source])

    def test_original_svg_provenance_and_safety(self):
        original = self.ext / 'assets/icon-source.svg'
        data = svg('<path d="M0 0h64v32z"/>', dimensions='viewBox="0 0 64 32"')
        original.write_bytes(data)
        registry = self.registry()
        record = registry['icons']['example']
        record['source_sha256'] = hashlib.sha256(data).hexdigest()
        record['transformation'] = 'Rendered on a transparent square canvas for this synthetic fixture.'
        file = self.root / 'icon-sources.json'
        file.write_text(json.dumps(registry))
        icons.validate_registry(self.root, [self.source])
        record['source_sha256'] = '0' * 64
        file.write_text(json.dumps(registry))
        with self.assertRaisesRegex(ValueError, 'source_sha256'):
            icons.validate_registry(self.root, [self.source])
        record.pop('source_sha256')
        file.write_text(json.dumps(registry))
        original.write_bytes(svg('<script>unsafe</script>'))
        with self.assertRaises(ValueError):
            icons.validate_registry(self.root, [self.source])

    def test_original_png_can_be_non_square_but_display_icon_cannot(self):
        data = png(512, 256)
        (self.ext / 'assets/icon-source.png').write_bytes(data)
        registry = self.registry()
        record = registry['icons']['example']
        record.update(source_path='assets/icon-source.png', source_sha256=hashlib.sha256(data).hexdigest(),
                      transformation='Synthetic image fitted to a square without changing its aspect ratio.')
        file = self.root / 'icon-sources.json'
        file.write_text(json.dumps(registry))
        icons.validate_registry(self.root, [self.source])
        with self.assertRaises(ValueError):
            icons.validate_image(data, 'assets/icon.png')
        record['source_path'] = 'assets/../../outside.png'
        file.write_text(json.dumps(registry))
        with self.assertRaisesRegex(ValueError, 'source_path'):
            icons.validate_registry(self.root, [self.source])

    def test_author_schema_and_python_path_validation_agree(self):
        import re
        schema = json.loads((REPO / 'schema/extension/author.schema.json').read_text())['$defs']['IconPath']
        for value in ('assets/icon.png', 'assets/nested/icon.svg', 'assets/../icon.png', 'assets//icon.png', 'assets/.hidden.svg', 'assets/icon.gif', 'assets/' + 'x' * 240 + '.png'):
            self.assertEqual(icons.valid_path(value), len(value) <= schema['maxLength'] and bool(re.fullmatch(schema['pattern'], value)), value)

    def test_package_keeps_assets_but_not_runtime_icon(self):
        (self.root / 'scripts/extensions').mkdir(parents=True)
        for name in ('package.sh', 'manifest.py', 'catalog.py', 'config_form.py', 'icons.py'):
            shutil.copy2(REPO / 'scripts/extensions' / name, self.root / 'scripts/extensions' / name)
        nav_icon = png(256, 256)
        (self.ext / 'assets/nav-icon.png').write_bytes(nav_icon)
        r = subprocess.run([host_bash.bash(), 'scripts/extensions/package.sh', 'example'], cwd=self.root, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        with tarfile.open(self.root / 'dist/example-0.1.0.tar.gz') as archive:
            for name in (manifest.NEW, manifest.OLD):
                runtime = json.load(archive.extractfile('example/' + name))
                self.assertFalse(set(runtime) & {'icon', 'tags', 'replaces'})
            self.assertEqual(archive.extractfile('example/assets/icon.png').read(), png())
            self.assertEqual(archive.extractfile('example/assets/nav-icon.png').read(), nav_icon)
            self.assertEqual(archive.extractfile('example/assets/LICENSE').read(), (self.ext / 'assets/LICENSE').read_bytes())
        self.assertEqual(json.loads((self.ext / manifest.NEW).read_text()), self.source)


if __name__ == '__main__':
    unittest.main()
