import errno
import importlib.util
import io
import os
from pathlib import Path
import tempfile
import sys
import unittest
from unittest import mock
import zipfile

sys.dont_write_bytecode = True

spec = importlib.util.spec_from_file_location('save_download', Path(__file__).with_name('save-download.py'))
helper = importlib.util.module_from_spec(spec)
spec.loader.exec_module(helper)


class DownloadSaveTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory(prefix='cage-download-test-')
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.source = self.root / 'source'
        self.source.write_bytes(b'complete download\x00data')
        self.workspace = self.root / 'workspace'
        self.workspace.mkdir()

    def copy(self, name='report.txt'):
        fd = os.open(self.source, os.O_RDONLY | os.O_NOFOLLOW)
        try:
            return helper.copy_to_workspace(fd, self.source.stat().st_size, str(self.workspace), name)
        finally:
            os.close(fd)

    def test_atomic_publish_does_not_overwrite_existing_file_or_symlink(self):
        destination = self.workspace / 'Downloads'
        destination.mkdir()
        (destination / 'report.txt').write_text('original')
        (destination / 'report (1).txt').symlink_to(self.source)
        result = self.copy()
        self.assertEqual(Path(result['path']).name, 'report (2).txt')
        self.assertEqual(Path(result['path']).read_bytes(), self.source.read_bytes())
        self.assertEqual((destination / 'report.txt').read_text(), 'original')
        self.assertTrue((destination / 'report (1).txt').is_symlink())
        self.assertFalse(list(destination.glob('.cage-download-*')))

    def test_name_without_extension_gets_one_from_file_header(self):
        samples = {
            'clock_neon_ink_banana': (b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR', 'clock_neon_ink_banana.png'),
            'Gemini_Generated_Image_pmgu': (b'\xff\xd8\xff\xe0\x00\x10JFIF', 'Gemini_Generated_Image_pmgu.jpg'),
            'sticker': (b'RIFF\x24\x00\x00\x00WEBPVP8 ', 'sticker.webp'),
            'melody': (b'MThd\x00\x00\x00\x06', 'melody.mid'),
            'logo': (b'\xef\xbb\xbf<?xml version="1.0"?>\n<!-- export -->\n<svg xmlns="http://www.w3.org/2000/svg"/>', 'logo.svg'),
            'notes': (b'plain text without a signature', 'notes'),
        }
        for name, (data, expected) in samples.items():
            with self.subTest(name=name):
                self.source.write_bytes(data)
                result = self.copy(name)
                self.assertEqual(result['name'], expected)
                self.assertEqual(Path(result['path']), self.workspace / 'Downloads' / expected)
                self.assertEqual(Path(result['path']).read_bytes(), data)

    def _make_zip(self, entries):
        buf = io.BytesIO()
        with zipfile.ZipFile(buf, 'w') as zf:
            for entry_name, content, compress in entries:
                zf.writestr(zipfile.ZipInfo(entry_name), content, compress_type=compress)
        return buf.getvalue()

    def test_existing_extension_is_kept_even_when_header_differs(self):
        self.source.write_bytes(b'\x89PNG\r\n\x1a\n')
        for name in ('photo.jpeg', 'Report v1.2', 'data.001'):
            with self.subTest(name=name):
                self.assertEqual(self.copy(name)['name'], name)

    def test_ftyp_containers_trailing_dot_and_long_utf8_names(self):
        samples = [
            ('avif_from_mif1', b'\x00\x00\x00\x1cftypmif1\x00\x00\x00\x00mif1avif', 'avif_from_mif1.avif'),
            ('heic_photo', b'\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1', 'heic_photo.heic'),
            ('clip', b'\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isommp41', 'clip.mp4'),
            ('audio', b'\x00\x00\x00\x18ftypM4A \x00\x00\x00\x00M4A ', 'audio.m4a'),
            ('movie', b'\x00\x00\x00\x18ftypqt  \x00\x00\x00\x00qt  ', 'movie.mov'),
            ('trailing_dot.', b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR', 'trailing_dot.png'),
        ]
        for name, data, expected in samples:
            with self.subTest(name=name):
                self.source.write_bytes(data)
                result = self.copy(name)
                self.assertEqual(result['name'], expected)
                self.assertEqual(Path(result['path']).read_bytes(), data)

        payload = b'\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR'
        self.source.write_bytes(payload)
        long_name = '图' * 85  # 255 UTF-8 bytes
        first = self.copy(long_name)
        second = self.copy(long_name)
        self.assertTrue(first['name'].endswith('.png'))
        self.assertTrue(second['name'].endswith(' (1).png'))
        self.assertLessEqual(len(first['name'].encode('utf-8')), 255)
        self.assertLessEqual(len(second['name'].encode('utf-8')), 255)
        self.assertEqual(Path(second['path']).read_bytes(), payload)

    def test_zip_container_distinguishes_ooxml_epub_odf_and_plain_zip(self):
        cases = [
            ('doc_export', self._make_zip([('[Content_Types].xml', b'<Types/>', zipfile.ZIP_DEFLATED), ('word/document.xml', b'<w/>', zipfile.ZIP_DEFLATED)]), 'doc_export.docx'),
            ('sheet_export', self._make_zip([('[Content_Types].xml', b'<Types/>', zipfile.ZIP_DEFLATED), ('xl/workbook.xml', b'<x/>', zipfile.ZIP_DEFLATED)]), 'sheet_export.xlsx'),
            ('slides_export', self._make_zip([('[Content_Types].xml', b'<Types/>', zipfile.ZIP_DEFLATED), ('ppt/presentation.xml', b'<p/>', zipfile.ZIP_DEFLATED)]), 'slides_export.pptx'),
            ('book_export', self._make_zip([('mimetype', b'application/epub+zip', zipfile.ZIP_STORED), ('META-INF/container.xml', b'<c/>', zipfile.ZIP_DEFLATED)]), 'book_export.epub'),
            ('text_export', self._make_zip([('mimetype', b'application/vnd.oasis.opendocument.text', zipfile.ZIP_STORED)]), 'text_export.odt'),
            ('bundle_export', self._make_zip([('readme.txt', b'hello', zipfile.ZIP_DEFLATED)]), 'bundle_export.zip'),
        ]
        for raw_name, payload, expected in cases:
            with self.subTest(raw_name=raw_name):
                self.source.write_bytes(payload)
                result = self.copy(raw_name)
                self.assertEqual(result['name'], expected)
                self.assertEqual(Path(result['path']).name, expected)
                self.assertEqual(Path(result['path']).read_bytes(), payload)

    def test_added_extension_takes_part_in_duplicate_numbering(self):
        destination = self.workspace / 'Downloads'
        destination.mkdir()
        (destination / 'image.png').write_text('original')
        self.source.write_bytes(b'\x89PNG\r\n\x1a\n')
        result = self.copy('image')
        self.assertEqual(result['name'], 'image (1).png')
        self.assertEqual((destination / 'image.png').read_text(), 'original')

    def test_write_failure_keeps_source_and_publishes_no_partial_file(self):
        with mock.patch.object(helper.os, 'fsync', side_effect=OSError(errno.ENOSPC, 'full')):
            with self.assertRaises(OSError):
                self.copy()
        self.assertTrue(self.source.exists())
        self.assertEqual(list((self.workspace / 'Downloads').iterdir()), [])
        result = self.copy()
        self.assertEqual(Path(result['path']).read_bytes(), self.source.read_bytes())

    def test_symlink_download_directory_is_refused(self):
        outside = self.root / 'outside'
        outside.mkdir()
        (self.workspace / 'Downloads').symlink_to(outside, target_is_directory=True)
        with self.assertRaises(OSError):
            self.copy()
        self.assertEqual(list(outside.iterdir()), [])

    def test_cleanup_does_not_delete_replaced_source(self):
        directory = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, directory)
        original = self.source.stat()
        self.source.rename(self.root / 'original')
        self.source.write_text('replacement')
        self.assertFalse(helper.remove_source_if_unchanged(directory, 'source', original))
        self.assertEqual(self.source.read_text(), 'replacement')
        current = self.source.stat()
        self.assertTrue(helper.remove_source_if_unchanged(directory, 'source', current))
        self.assertFalse(self.source.exists())

    def test_only_fixed_guid_and_leaf_names_are_accepted(self):
        valid = '01234567-89ab-cdef-0123-456789abcdef'
        helper.checked_download(valid, '中文文件.txt')
        for name in ('../outside', '/absolute', '.', '..', 'bad\0name'):
            with self.assertRaises(ValueError):
                helper.checked_download(valid, name)
        with self.assertRaises(ValueError):
            helper.checked_download('../outside', 'report.txt')

    def test_cleanup_keeps_source_modified_after_copy(self):
        directory = os.open(self.root, os.O_RDONLY | os.O_DIRECTORY)
        self.addCleanup(os.close, directory)
        original = self.source.stat()
        with self.source.open('ab') as changed:
            changed.write(b'new bytes')
        self.assertFalse(helper.remove_source_if_unchanged(directory, 'source', original))
        self.assertTrue(self.source.read_bytes().endswith(b'new bytes'))

    def test_growing_source_during_copy_is_refused_without_publishing(self):
        fd = os.open(self.source, os.O_RDONLY | os.O_NOFOLLOW)
        self.addCleanup(os.close, fd)
        initial_size = self.source.stat().st_size
        real_read = helper.os.read
        appended = False

        def growing_read(read_fd, count):
            nonlocal appended
            data = real_read(read_fd, count)
            if not appended and read_fd == fd:
                appended = True
                with self.source.open('ab') as writer:
                    writer.write(b'more-video-frames')
            return data

        with mock.patch.object(helper.os, 'read', side_effect=growing_read):
            with self.assertRaises(OSError):
                helper.copy_to_workspace(fd, initial_size, str(self.workspace), 'video.mp4')
        self.assertEqual(list((self.workspace / 'Downloads').iterdir()), [])


if __name__ == '__main__':
    unittest.main()
