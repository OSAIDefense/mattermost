// Minimal RFC 6455 server side (text, ping/pong, close), dependency-free.
// Enough for a fixture; not a general-purpose implementation.
'use strict';

const crypto = require('node:crypto');

const GUID = '258EAFA5-E914-47DA-95CA-C5AB0DC85B11';

function encode(opcode, payload) {
    const len = payload.length;
    let header;
    if (len < 126) {
        header = Buffer.from([0x80 | opcode, len]);
    } else if (len < 65536) {
        header = Buffer.alloc(4);
        header[0] = 0x80 | opcode;
        header[1] = 126;
        header.writeUInt16BE(len, 2);
    } else {
        header = Buffer.alloc(10);
        header[0] = 0x80 | opcode;
        header[1] = 127;
        header.writeBigUInt64BE(BigInt(len), 2);
    }
    return Buffer.concat([header, payload]);
}

class Conn {
    constructor(socket, onText, onClose) {
        this.socket = socket;
        this.open = true;
        let buf = Buffer.alloc(0);
        let fragments = [];
        socket.on('data', (chunk) => {
            buf = Buffer.concat([buf, chunk]);
            for (;;) {
                if (buf.length < 2) {
                    return;
                }
                const fin = (buf[0] & 0x80) !== 0;
                const opcode = buf[0] & 0x0f;
                const masked = (buf[1] & 0x80) !== 0;
                let len = buf[1] & 0x7f;
                let off = 2;
                if (len === 126) {
                    if (buf.length < 4) {
                        return;
                    }
                    len = buf.readUInt16BE(2);
                    off = 4;
                } else if (len === 127) {
                    if (buf.length < 10) {
                        return;
                    }
                    len = Number(buf.readBigUInt64BE(2));
                    off = 10;
                }
                const maskOff = off;
                if (masked) {
                    off += 4;
                }
                if (buf.length < off + len) {
                    return;
                }
                const payload = Buffer.from(buf.subarray(off, off + len));
                if (masked) {
                    for (let i = 0; i < len; i++) {
                        payload[i] ^= buf[maskOff + (i % 4)];
                    }
                }
                buf = buf.subarray(off + len);
                if (opcode === 0x8) {
                    this.close(1000);
                    return;
                }
                if (opcode === 0x9) {
                    this._write(encode(0xA, payload));
                    continue;
                }
                if (opcode === 0xA) {
                    continue;
                }
                fragments.push(payload);
                if (fin) {
                    const text = Buffer.concat(fragments).toString('utf8');
                    fragments = [];
                    onText(text);
                }
            }
        });
        const closed = () => {
            if (this.open) {
                this.open = false;
                onClose();
            }
        };
        socket.on('close', closed);
        socket.on('error', closed);
    }

    _write(frame) {
        if (this.open) {
            this.socket.write(frame);
        }
    }

    send(obj) {
        this._write(encode(0x1, Buffer.from(JSON.stringify(obj))));
    }

    close(code) {
        if (!this.open) {
            return;
        }
        const payload = Buffer.alloc(2);
        payload.writeUInt16BE(code, 0);
        this._write(encode(0x8, payload));
        this.socket.end();
        this.socket.destroy();
    }
}

// Completes the handshake and returns a Conn, or null after writing an HTTP error.
function accept(req, socket, onText, onClose) {
    const key = req.headers['sec-websocket-key'];
    if (!key || (req.headers.upgrade || '').toLowerCase() !== 'websocket') {
        socket.end('HTTP/1.1 400 Bad Request\r\n\r\n');
        return null;
    }
    const acceptKey = crypto.createHash('sha1').update(key + GUID).digest('base64');
    socket.write('HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n' +
        `Sec-WebSocket-Accept: ${acceptKey}\r\n\r\n`);
    return new Conn(socket, onText, onClose);
}

module.exports = {accept};
