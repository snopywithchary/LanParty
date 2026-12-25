// VERSIONINFO uses 16-bit lengths and 32-bit alignment. String values count
// UTF-16 code units including the terminator, binary values count bytes.
import assert from 'node:assert/strict';

function words(numbers, width = 2) {
  const bytes = Buffer.alloc(numbers.length * width);
  numbers.forEach((n, i) => bytes.writeUIntLE(n, i * width, width));
  return bytes;
}

const wide = (text) => Buffer.from(text + '\0', 'utf16le');

function block(key, value, children = []) {
  const text = typeof value === 'string';
  const data = text ? wide(value) : (value ?? Buffer.alloc(0));
  const header = words([0, text ? data.length / 2 : data.length, value === undefined || text ? 1 : 0]);
  const chunks = [header, wide(key)];
  for (const item of [data, ...children]) {
    const length = chunks.reduce((n, b) => n + b.length, 0);
    chunks.push(Buffer.alloc((4 - (length % 4)) % 4), item);
  }
  const out = Buffer.concat(chunks);
  out.writeUInt16LE(out.length);
  return out;
}

export function versionInfo(version, filename, description) {
  const [major, minor, patch] = version.split('.').map(Number);
  assert([major, minor, patch].every((n) => Number.isInteger(n) && n >= 0 && n <= 65535));
  const ms = major * 65536 + minor,
    ls = patch * 65536;
  const fixed = words([0xfeef04bd, 0x10000, ms, ls, ms, ls, 0x3f, 0, 0x40004, 1, 0, 0, 0], 4);
  const fields = {
    FileDescription: description,
    FileVersion: version,
    InternalName: filename.slice(0, -4),
    OriginalFilename: filename,
    ProductName: '同频 LAN',
    ProductVersion: version,
    LegalCopyright: 'Tongpin LAN',
  };
  const table = block(
    '080404B0',
    undefined,
    Object.entries(fields).map(([key, v]) => block(key, v)),
  );
  return block('VS_VERSION_INFO', fixed, [
    block('StringFileInfo', undefined, [table]),
    block('VarFileInfo', undefined, [block('Translation', words([2052, 1200]))]),
  ]);
}

// Convert each ICO directory entry into an RT_GROUP_ICON entry referencing
// its own RT_ICON resource. Preserve the original size and colour variants.
export function icons(ico) {
  const count = ico.readUInt16LE(4);
  assert(ico.readUInt32LE(0) === 65536 && count > 0 && 6 + count * 16 <= ico.length, '无效的桌面图标');
  const directory = [ico.subarray(0, 6)];
  const images = [];
  for (let index = 0; index < count; index++) {
    const p = 6 + index * 16;
    const n = ico.readUInt32LE(p + 8),
      offset = ico.readUInt32LE(p + 12);
    assert(n > 0 && offset >= 6 + count * 16 && offset + n <= ico.length, '桌面图标数据不完整');
    directory.push(ico.subarray(p, p + 12), words([index + 1]));
    images.push({ type: 3, id: index + 1, data: ico.subarray(offset, offset + n).toString('base64') });
  }
  return [...images, { type: 14, id: 1, data: Buffer.concat(directory).toString('base64') }];
}

export function mayHaveCertificate(bytes) {
  const pe = bytes.readUInt32LE(60),
    optional = pe + 24;
  assert.equal(bytes.readUInt32LE(pe), 0x4550);
  assert.equal(bytes.readUInt16LE(optional), 0x20b, '需要 PE32+');
  const security = optional + 112 + 4 * 8;
  return bytes.readUInt32LE(security) !== 0 || bytes.readUInt32LE(security + 4) !== 0;
}

// EndUpdateResource relocates .symtab when it inserts .rsrc, but leaves
// IMAGE_FILE_HEADER.PointerToSymbolTable at its old offset. Even -s -w Go
// binaries use this pointer for the COFF string table. Accept only a verified
// move of intact sections in an unsigned staging copy.
function sections(bytes) {
  const pe = bytes.readUInt32LE(60);
  const start = pe + 24 + bytes.readUInt16LE(pe + 20);
  const entries = new Map();
  for (let i = 0; i < bytes.readUInt16LE(pe + 6); i++) {
    const j = start + 40 * i;
    const name = bytes.toString('ascii', j, j + 8).replaceAll('\0', '');
    if (name === '.rsrc') continue;
    const offset = bytes.readUInt32LE(j + 20),
      length = bytes.readUInt32LE(j + 16);
    assert(!entries.has(name) && offset + length <= bytes.length, '无法核验 PE 节 ' + name);
    entries.set(name, { offset, data: bytes.subarray(offset, offset + length) });
  }
  return { pe, entries, pointer: bytes.readUInt32LE(pe + 12) };
}

export function syncGoSymbols(original, staged) {
  if (original.equals(staged)) return false;
  assert(!mayHaveCertificate(original) && !mayHaveCertificate(staged), '禁止修改已签名程序');
  const before = sections(original),
    after = sections(staged);
  assert.equal(before.entries.size, after.entries.size);
  for (const [name, section] of before.entries) {
    assert(after.entries.get(name)?.data.equals(section.data), '写入资源改变了程序节 ' + name);
  }
  const offset = after.entries.get('.symtab')?.offset;
  if (!before.pointer || after.pointer === offset) return false;
  assert(
    offset && before.pointer === before.entries.get('.symtab')?.offset && after.pointer === before.pointer,
  );
  assert.equal(staged.readUInt32LE(after.pe + 24 + 64), 0, '拒绝更改已有校验字段的 PE');
  staged.writeUInt32LE(offset, after.pe + 12);
  return true;
}
