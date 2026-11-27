import argparse
import contextlib
import io
import json
import math
from pathlib import Path
import shutil
import sqlite3
import subprocess
import tempfile
import unittest
from unittest.mock import MagicMock, patch

import suggest_categories as cli

MODELS = {'vision': {'name': 'vision', 'digest': 'v1'}, 'embedding': {'name': 'embedding', 'digest': 'e1'}}


def arguments(**updates):
    values = dict(model='vision', embedding_model='embedding', ollama_url='http://127.0.0.1:11434',
                  timeout=5, connect_timeout=1, read_timeout=2, progress_interval=1, token=None, frames=5,
                  root=None, limit=None, include_categorized=False, include_protected=False)
    return argparse.Namespace(**dict(values, **updates))


class SuggestionTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name) / 'media'
        self.root.mkdir()
        self.db_path = Path(self.tmp.name) / 'videos.sqlite3'
        self.db = sqlite3.connect(self.db_path)
        self.addCleanup(self.db.close)
        self.db.row_factory = sqlite3.Row
        self.db.execute('CREATE TABLE videos(id INTEGER PRIMARY KEY,root TEXT,path TEXT,category TEXT,media_type TEXT,size_bytes INTEGER,mtime REAL,missing INTEGER)')
        self.db.execute('CREATE TABLE category_protection(category TEXT)')
        for index in range(1, 5):
            path = self.root / f'{index}.jpg'
            path.write_bytes(b'fixture')
            info = path.stat()
            self.db.execute('INSERT INTO videos VALUES(?,?,?,?,?,?,?,0)',
                            (index, str(self.root), str(path), 'Uncategorized', 'image', info.st_size, info.st_mtime))
        self.db.commit()

    def item(self, index):
        return dict(self.db.execute('SELECT * FROM videos WHERE id=?', (index,)).fetchone())

    def test_clustering_outliers_minimum_and_determinism(self):
        entries = [dict(snapshot={'id': i + 1}, _vector=v, description='fixture') for i, v in enumerate(
            [[1., 0], [1., 0], [1., 0], [-1., 0], [-1., 0], [-1., 0], [0, 1.]])]
        groups, ungrouped = cli.discover(entries, .65, 3)
        self.assertEqual([[e['snapshot']['id'] for e in g['items']] for g in groups], [[1, 2, 3], [4, 5, 6]])
        self.assertEqual(ungrouped[0]['snapshot']['id'], 7)
        again, _ = cli.discover(list(reversed(entries)), .65, 3)
        self.assertEqual(groups, again)
        self.assertTrue(all(e['similarity'] == 1 for g in groups for e in g['items']))
        self.assertEqual(cli.discover(entries[:2], .65, 3)[0], [])
        # Complete linkage avoids joining a chain whose endpoints are dissimilar.
        chain = [dict(snapshot={'id': i}, _vector=[math.cos(a), math.sin(a)]) for i, a in enumerate([0, math.pi/6, math.pi/3])]
        groups, _ = cli.discover(chain, .8, 2)
        self.assertEqual(len(groups[0]['items']), 2)

    def test_filters(self):
        self.db.execute("UPDATE videos SET category='Travel' WHERE id=2")
        self.db.execute("UPDATE videos SET category='Private' WHERE id=3")
        self.db.execute("UPDATE videos SET missing=1 WHERE id=4")
        self.db.execute("INSERT INTO category_protection VALUES('Private')")
        self.db.commit()
        self.assertEqual([i['id'] for i in cli.selected_media(self.db, arguments())[1]], [1])
        self.assertEqual([i['id'] for i in cli.selected_media(self.db, arguments(include_categorized=True))[1]], [1, 2])
        self.assertEqual([i['id'] for i in cli.selected_media(self.db, arguments(include_categorized=True, include_protected=True))[1]], [1, 2, 3])

    def test_snapshot_cache_invalidation(self):
        args = arguments()
        source = cli.snapshot(self.item(1))
        key = cli.cache_key(self.db_path, source, args, MODELS)
        self.assertEqual(key, cli.cache_key(self.db_path, source, args, MODELS))
        self.assertNotEqual(key, cli.cache_key(self.db_path, source, arguments(frames=3), MODELS))
        self.assertNotEqual(key, cli.cache_key(self.db_path, source, args, dict(MODELS, vision={'digest': 'new'})))
        with patch.object(cli, 'PROMPT_VERSION', 'changed'):
            self.assertNotEqual(key, cli.cache_key(self.db_path, source, args, MODELS))
        changed = dict(source, identity=dict(source['identity'], inode='9999'))
        self.assertNotEqual(key, cli.cache_key(self.db_path, changed, args, MODELS))
        Path(source['path']).write_bytes(b'new content')
        with self.assertRaisesRegex(ValueError, 'scan'):
            cli.snapshot(self.item(1))

    def test_descriptions_embeddings_and_names_are_validated(self):
        with patch.object(cli, 'chat', return_value={'subjects': 'beaches', 'setting': 'outdoor', 'activity': '', 'ambiguous': False}):
            self.assertEqual(cli.describe(arguments(), ['preview']), ('beaches. outdoor', False))
        for result in ({}, {'subjects': 12, 'setting': '', 'activity': '', 'ambiguous': False}):
            with patch.object(cli, 'chat', return_value=result), self.assertRaises(ValueError):
                cli.describe(arguments(), ['preview'])
        for vector in ([0, 0], [math.nan, 1], ['invalid'], []):
            with patch.object(cli, 'request_json', return_value={'embeddings': [vector]}), self.assertRaises(ValueError):
                cli.embed(arguments(), 'beaches')
        with patch.object(cli, 'request_json', return_value={'embeddings': [[3, 4]]}):
            self.assertEqual(cli.embed(arguments(), 'beaches'), [.6, .8])
        with patch.object(cli, 'chat', return_value={'name': '../escape'}), self.assertRaises(ValueError):
            cli.suggest_name(arguments(), ['description'])
        with patch.object(cli, 'request_json', return_value={'models': []}), self.assertRaisesRegex(ValueError, 'not installed'):
            cli.model_identities(arguments())

    def test_embedding_transport_errors_and_wire_format(self):
        args = arguments()
        response = MagicMock()
        response.__enter__.return_value = response
        response.status = 200
        response.read.return_value = b'{"embeddings":[[3,4]]}'
        connection = MagicMock()
        connection.getresponse.return_value = response
        with patch.object(cli.http.client, 'HTTPConnection', return_value=connection):
            self.assertEqual(cli.embed(args, 'beach'), [.6, .8])
            call = connection.request.call_args
            self.assertEqual(call.args[:2], ('POST', '/api/embed'))
            self.assertEqual(json.loads(call.kwargs['body']), {'model': 'embedding', 'input': 'beach', 'truncate': False})
            response.status = 404
            with self.assertRaisesRegex(ValueError, 'HTTP 404'):
                cli.embed(args, 'beach')
            response.status = 200
            response.read.return_value = b'not json'
            with self.assertRaises(ValueError):
                cli.embed(args, 'beach')
            connection.connect.side_effect = TimeoutError('connection timeout')
            with self.assertRaises(TimeoutError):
                cli.embed(args, 'beach')
        with self.assertRaisesRegex(ValueError, 'HTTP'):
            cli.request_json(arguments(ollama_url='file:///tmp/model'), '/api/tags')

    def test_report_resume_errors_and_read_only_database(self):
        original = self.db_path.read_bytes()
        output = Path(self.tmp.name) / 'report.json'
        args = ['--db', str(self.db_path), '--model', 'vision', '--embedding-model', 'embedding', '--report', str(output)]
        with patch.object(cli, 'model_identities', return_value=MODELS), patch.object(cli, 'previews', return_value=['preview']) as previews, \
             patch.object(cli, 'describe', side_effect=[('beaches', False)] * 3 + [('unclear', True)]) as describe, \
             patch.object(cli, 'embed', return_value=[1., 0.]) as embed, patch.object(cli, 'suggest_name', return_value='Beaches'), \
             contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(cli.run(args), 0)
            self.assertEqual(describe.call_count, 4)
            self.assertEqual(embed.call_count, 3)
            self.assertTrue(previews.call_args.kwargs['exact_frames'])
        report = json.loads(output.read_text())
        self.assertEqual(report['version'], 1)
        self.assertEqual(len(report['groups']), 1)
        self.assertEqual(len(report['ungrouped']), 1)
        self.assertNotIn('_vector', output.read_text())
        self.assertEqual(original, self.db_path.read_bytes())
        args[-1] = str(Path(self.tmp.name) / 'resumed.json')
        with patch.object(cli, 'model_identities', return_value=MODELS), patch.object(cli, 'previews', side_effect=AssertionError('must reuse')), \
             patch.object(cli, 'embed', side_effect=AssertionError('must reuse')), patch.object(cli, 'suggest_name', side_effect=TimeoutError('timeout')), \
             contextlib.redirect_stderr(io.StringIO()):
            self.assertEqual(cli.run(args), 1)
        resumed = json.loads(Path(args[-1]).read_text())
        self.assertEqual(resumed['groups'][0]['suggested_name'], 'Suggested group 1')
        self.assertEqual(len(resumed['errors']), 1)

    def test_partial_embedding_failure_reuses_description(self):
        for attempt in range(2):
            args = ['--db', str(self.db_path), '--model', 'vision', '--embedding-model', 'embedding', '--limit', '1',
                    '--report', str(Path(self.tmp.name) / f'attempt-{attempt}.json')]
            with patch.object(cli, 'model_identities', return_value=MODELS), patch.object(cli, 'previews', return_value=['preview']), \
                 patch.object(cli, 'describe', return_value=('beaches', False)) as describe, \
                 patch.object(cli, 'embed', side_effect=TimeoutError('timeout') if attempt == 0 else None, return_value=[1., 0.]), \
                 contextlib.redirect_stderr(io.StringIO()):
                self.assertEqual(cli.run(args), 1 if attempt == 0 else 0)
                self.assertEqual(describe.call_count, 1 if attempt == 0 else 0)

    @unittest.skipUnless(shutil.which('ffmpeg') and shutil.which('ffprobe'), 'FFmpeg required')
    def test_actual_image_and_five_video_previews(self):
        def ffmpeg(*args):
            subprocess.run(['ffmpeg', '-v', 'error', '-y', '-nostdin', *args], check=True, timeout=30)
        image = self.root / 'image.jpg'
        video = self.root / 'video.mp4'
        resized = self.root / 'small.mp4'
        ffmpeg('-f', 'lavfi', '-i', 'testsrc2=size=160x120:rate=10', '-frames:v', '1', '-threads', '1', str(image))
        ffmpeg('-f', 'lavfi', '-i', 'testsrc2=size=160x120:rate=10', '-t', '2', '-c:v', 'mpeg4', '-threads', '1', str(video))
        ffmpeg('-i', str(video), '-vf', 'scale=80:60', '-c:v', 'mpeg4', '-threads', '1', str(resized))
        self.assertEqual(len(cli.previews({'path': str(image), 'media_type': 'image'}, 5, 10, exact_frames=True)), 1)
        for path in (video, resized):
            self.assertEqual(len(cli.previews({'path': str(path), 'media_type': 'video'}, 5, 10, exact_frames=True)), 5)


if __name__ == '__main__':
    unittest.main()
