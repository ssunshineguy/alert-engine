import { request as secureRequest } from 'node:https';
import { randomUUID } from 'node:crypto';
import { open, realpath } from 'node:fs/promises';
import { createServer, request, STATUS_CODES } from 'node:http';
import { extname, isAbsolute, relative, resolve, sep } from 'node:path';
import { pipeline } from 'node:stream';
import { fileURLToPath, pathToFileURL } from 'node:url';

const LOOPBACK = '127.0.0.1';
const DEFAULT_FRONTEND_PORT = 18084;
const DEFAULT_API = 'http://127.0.0.1:18083';
const DEFAULT_WORKER = 'http://127.0.0.1:18085';
const DEFAULT_UPSTREAM_TIMEOUT_MS = 120000;
const PUBLIC_DIRECTORY = fileURLToPath(new URL('./public/', import.meta.url));

const CONTENT_TYPES = new Map([
    ['.html', 'text/html; charset=utf-8'],
    ['.css', 'text/css; charset=utf-8'],
    ['.mjs', 'text/javascript; charset=utf-8'],
    ['.js', 'text/javascript; charset=utf-8'],
    ['.svg', 'image/svg+xml'],
    ['.png', 'image/png'],
    ['.jpg', 'image/jpeg'],
    ['.jpeg', 'image/jpeg'],
    ['.webp', 'image/webp'],
    ['.ico', 'image/x-icon'],
    ['.woff2', 'font/woff2'],
]);

const CONNECTION_HEADERS = [
    'connection', 'keep-alive', 'proxy-authenticate', 'proxy-authorization',
    'proxy-connection', 'te', 'trailer', 'transfer-encoding', 'upgrade',
];

function portableHeaders(headers) {
    const excluded = new Set(CONNECTION_HEADERS);
    for (const token of (headers.connection ?? '').split(',')) {
        excluded.add(token.trim().toLowerCase());
    }
    return Object.fromEntries(Object.entries(headers).filter(([name]) => !excluded.has(name)));
}

function requestPath(target) {
    if (!target?.startsWith('/') || target.startsWith('//') || target.includes('#')) {
        return null;
    }
    const encoded = target.split('?', 1)[0];
    try {
        const path = decodeURIComponent(encoded);
        if (/[\\\p{Cc}]/u.test(path) || path.split('/').some(part => part === '.' || part === '..')) {
            return null;
        }
        return path;
    } catch {
        return null;
    }
}

function problem(req, res, status, detail) {
    if (res.destroyed || res.writableEnded) {
        return;
    }
    if (res.headersSent) {
        res.destroy();
        return;
    }
    const suppliedIDs = req.headersDistinct['x-request-id'] ?? [];
    const id = suppliedIDs.length === 1 && /^[A-Za-z0-9._-]{1,128}$/.test(suppliedIDs[0])
        ? suppliedIDs[0]
        : randomUUID();
    const title = STATUS_CODES[status];
    const payload = JSON.stringify({ type: 'about:blank', title, status, detail, request_id: id });
    res.writeHead(status, {
        'Content-Type': 'application/problem+json',
        'Content-Length': Buffer.byteLength(payload),
        'Cache-Control': 'no-store',
        'X-Content-Type-Options': 'nosniff',
        'X-Request-ID': id,
    });
    res.end(req.method === 'HEAD' ? undefined : payload);
}

async function serveFile(req, res, requestFile, publicDirectory) {
    if (req.method !== 'GET' && req.method !== 'HEAD') {
        res.setHeader('Allow', 'GET, HEAD');
        problem(req, res, 405, 'This method cannot read frontend assets.');
        return;
    }
    if (requestFile.split('/').some(part => part.startsWith('.'))) {
        problem(req, res, 404, 'Frontend asset not found.');
        return;
    }
    const path = requestFile === '/' ? '/index.html' : requestFile;
    const type = CONTENT_TYPES.get(extname(path));
    if (!type) {
        problem(req, res, 404, 'Frontend asset not found.');
        return;
    }

    let file;
    try {
        const root = await realpath(publicDirectory);
        const resolved = await realpath(resolve(root, '.' + path));
        const fromRoot = relative(root, resolved);
        if (fromRoot === '..' || fromRoot.startsWith('..' + sep) || isAbsolute(fromRoot)) {
            problem(req, res, 404, 'Frontend asset not found.');
            return;
        }

        file = await open(resolved);
        const info = await file.stat();
        if (!info.isFile() || CONTENT_TYPES.get(extname(resolved)) !== type) {
            problem(req, res, 404, 'Frontend asset not found.');
            return;
        }
        res.writeHead(200, {
            'Content-Type': type,
            'Content-Length': info.size,
            'Cache-Control': 'no-store',
            'X-Content-Type-Options': 'nosniff',
        });
        if (req.method === 'HEAD') {
            res.end();
            return;
        }

        const stream = file.createReadStream();
        file = undefined;
        pipeline(stream, res, () => {});
    } catch (error) {
        if (['ENOENT', 'ENOTDIR', 'EACCES', 'ELOOP'].includes(error.code)) {
            problem(req, res, 404, 'Frontend asset not found.');
        } else {
            problem(req, res, 500, 'The frontend could not load this asset.');
        }
    } finally {
        if (file) {
            await file.close();
        }
    }
}

function proxyAPI(req, res, api, timeoutMS) {
    const send = api.protocol === 'https:' ? secureRequest : request;
    const headers = { accept: 'application/json' };
    for (const key of ['content-length', 'content-type', 'x-request-id']) {
        if (req.headers[key]) headers[key] = req.headers[key];
    }
    const upstream = send(api, {
        method: req.method,
        path: req.url,
        headers,
    }, incoming => {
        const responseHeaders = portableHeaders(incoming.headers);
        delete responseHeaders['set-cookie'];
        responseHeaders['cache-control'] = 'no-store';
        res.writeHead(incoming.statusCode, responseHeaders);
        pipeline(incoming, res, () => {});
    });
    const timer = setTimeout(() => {
        problem(req, res, 504, 'The local API did not respond in time.');
        upstream.destroy();
    }, timeoutMS);
    upstream.on('error', () => {
        problem(req, res, 502, 'The local API is unavailable.');
    });
    upstream.on('upgrade', (_response, socket) => {
        socket.destroy();
        problem(req, res, 502, 'The local API returned an unsupported upgrade.');
    });
    req.on('close', () => {
        if (!req.complete) {
            upstream.destroy();
        }
    });
    res.on('close', () => {
        clearTimeout(timer);
        if (!res.writableFinished) {
            upstream.destroy();
        }
    });
    req.pipe(upstream);
}

export function createFrontendServer({
    api = new URL(DEFAULT_API),
    worker = new URL(DEFAULT_WORKER),
    publicDirectory = PUBLIC_DIRECTORY,
    hostPort,
    upstreamTimeoutMS = DEFAULT_UPSTREAM_TIMEOUT_MS,
} = {}) {
    return createServer({ headersTimeout: 5000, requestTimeout: 10000 }, (req, res) => {
        const path = requestPath(req.url);
        const local = /^(?:127\.0\.0\.1|localhost):([1-9]\d{0,4})$/.exec(req.headers.host);
        const port = local && Number(local[1]);
        if (!port || port > 65535 || (hostPort !== 0 && port !== hostPort && port !== req.socket.localPort) ||
            (req.headers.origin && req.headers.origin !== 'http://' + req.headers.host)) {
            problem(req, res, 403, 'Use the local frontend origin.');
        } else if (path === null) {
            problem(req, res, 400, 'Invalid request path.');
        } else if (/^\/(login|metrics|instruments|eval\/ticks|users\/[^/]+\/(alerts|rules(?:\/[^/]+(?:\/backtest)?)?))$/.test(req.url.split('?')[0])) {
            proxyAPI(req, res, path === '/eval/ticks' ? worker : api, upstreamTimeoutMS);
        } else {
            serveFile(req, res, path, publicDirectory).catch(() => {
                problem(req, res, 500, 'The frontend could not load this asset.');
            });
        }
    });
}

function readOrigin(name, fallback) {
    const url = new URL(process.env[name] || fallback);
    if (!['http:', 'https:'].includes(url.protocol) || url.href !== url.origin + '/') {
        throw new Error(name + ' must be an HTTP or HTTPS origin.');
    }
    return url;
}

function readPort(name, fallback, min) {
    const input = process.env[name];
    if (input === undefined) {
        return fallback;
    }
    if (!/^[0-9]+$/.test(input) || Number(input) < min || Number(input) > 65535) {
        throw new Error(name + ' must be a port number from ' + min + ' to 65535.');
    }
    return Number(input);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
    try {
        const frontendPort = readPort('FRONTEND_PORT', DEFAULT_FRONTEND_PORT, 0);
        const api = readOrigin('API_URL', DEFAULT_API);
        const worker = readOrigin('WORKER_URL', DEFAULT_WORKER);
        const host = process.env.FRONTEND_HOST || LOOPBACK;
        const hostPort = readPort('FRONTEND_HOST_PORT', undefined, 0);
        const server = createFrontendServer({ api, worker, hostPort });
        server.once('error', () => {
            console.error('Unable to bind the frontend listener.');
            process.exitCode = 1;
        });
        server.listen(frontendPort, host, () => {
            console.log('Frontend listening on ' + host + ':' + server.address().port);
        });
    } catch (error) {
        console.error(error.message);
        process.exitCode = 1;
    }
}
