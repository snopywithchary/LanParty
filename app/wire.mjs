// Shared message encoding for the V2 browser client and protocol fixtures.
import nacl from 'tweetnacl';
const enc = new TextEncoder(),
  dec = new TextDecoder();
export function b64(v) {
  if (typeof Buffer !== 'undefined') return Buffer.from(v).toString('base64url');
  let text = '';
  for (let i = 0; i < v.length; i += 8192) text += String.fromCharCode(...v.subarray(i, i + 8192));
  return btoa(text).replaceAll('+', '-').replaceAll('/', '_').replaceAll('=', '');
}
export function bytes(s) {
  if (typeof s !== 'string' || !/^[A-Za-z0-9_-]+$/.test(s)) throw new Error('数据格式错误');
  if (typeof Buffer !== 'undefined') return Buffer.from(s, 'base64url');
  const raw = atob(s.replaceAll('-', '+').replaceAll('_', '/'));
  const buf = new Uint8Array(raw.length);
  for (let i = 0; i < raw.length; i++) buf[i] = raw.charCodeAt(i);
  return buf;
}
export const identity = () => b64(nacl.randomBytes(32));
export const restoreKey = (secret) => nacl.box.keyPair.fromSecretKey(bytes(secret));
export function box(object, target, myKey) {
  const nonce = nacl.randomBytes(nacl.box.nonceLength);
  return {
    nonce: b64(nonce),
    data: b64(nacl.box(enc.encode(JSON.stringify(object)), nonce, target, myKey.secretKey)),
  };
}
export function unbox(packet, sender, myKey) {
  const data = nacl.box.open(bytes(packet.data), bytes(packet.nonce), sender, myKey.secretKey);
  if (!data) throw new Error('邀请或连接校验失败');
  return JSON.parse(dec.decode(data));
}
