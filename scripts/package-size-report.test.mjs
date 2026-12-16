import assert from 'node:assert/strict';
import { mkdir, mkdtemp, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { breakdown, measure, report } from './package-size-report.mjs';

const file = (name, size) => ({ name, size });
const folder = (name, children) => ({ name, size: children.reduce((sum, child) => sum + child.size, 0), children });

test('a folder holding most of the bytes is opened, small entries are grouped', () => {
  const tree = folder('', [
    file('app.exe', 40),
    folder('resources', [
      file('resources/core.exe', 300),
      folder('resources/runtime', [file('resources/runtime/vm.exe', 500), file('resources/runtime/setup.exe', 150)]),
    ]),
    file('LICENSE', 2),
    file('NOTICE', 1),
  ]);
  assert.deepEqual(breakdown(tree), [
    { name: 'resources/runtime/vm.exe', size: 500 },
    { name: 'resources/core.exe', size: 300 },
    { name: 'resources/runtime/setup.exe', size: 150 },
    { name: 'app.exe', size: 40 },
    { name: '2 smaller entries', size: 3 },
  ]);
});

test('a large folder stays one row when its contents would overflow the table', () => {
  const many = Array.from({ length: 30 }, (_, index) => file(`lib/${index}.dll`, 10));
  const parts = breakdown(folder('', [folder('lib', many), file('app.exe', 100)]));
  assert.deepEqual(parts, [{ name: 'lib/', size: 300 }, { name: 'app.exe', size: 100 }]);
});

test('files are measured as installed, without following links', async t => {
  const root = await mkdtemp(join(tmpdir(), 'size-report-'));
  t.after(() => rm(root, { recursive: true, force: true }));
  await mkdir(join(root, 'bin'));
  await writeFile(join(root, 'bin', 'tool'), Buffer.alloc(3 * 1024 * 1024));
  await writeFile(join(root, 'README'), 'text');
  await symlink(join(root, 'bin'), join(root, 'again'));
  const tree = measure(root);
  assert.equal(tree.size, 3 * 1024 * 1024 + 4);
  const text = report(tree, { title: 'Sample', packageSize: 1024 * 1024 });
  assert.match(text, /^### Sample\n/);
  assert.match(text, /\| `bin\/tool` \| 3\.0 \| 100% \|/);
  assert.match(text, /\| \*\*Installed\*\* \| \*\*3\.0\*\* \| \|/);
  assert.match(text, /\| \*\*Package\*\* \| \*\*1\.0\*\* \| \|/);
});
