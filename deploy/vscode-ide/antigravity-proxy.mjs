#!/usr/bin/env node
// antigravity-proxy.mjs
// Thin loopback reverse proxy: 127.0.0.1:8096 -> 127.0.0.1:8097 (code-server).
// Passes all traffic through untouched; rewrites Antigravity hub HTML served
// under code-server's /proxy/<port>/ so root-absolute asset/runtime paths work.
// No npm deps; runs on code-server's bundled Node or any Node >= 18.
import http from 'node:http';
import net from 'node:net';

const LISTEN_HOST = process.env.PROXY_LISTEN_HOST || '127.0.0.1';
const LISTEN_PORT = Number(process.env.PROXY_LISTEN_PORT || 8096);
const UPSTREAM_HOST = process.env.PROXY_UPSTREAM_HOST || '127.0.0.1';
const UPSTREAM_PORT = Number(process.env.PROXY_UPSTREAM_PORT || 8097);

function pathnameOf(url) { return (url || '/').split('?')[0]; }

function isCandidatePath(pathname) {
  return /^\/proxy\/\d+(\/|$)/.test(pathname);
}

const SHIM = [
  '<script>(function(){',
  'var P=(location.pathname.match(/^\\/proxy\\/\\d+/)||[""])[0];',
  'try{history.replaceState(history.state,"",(location.pathname.slice(P.length)||"/")+location.search+location.hash);}catch(e){}',
  // Prefix root-relative paths and same-host absolute URLs (http/https/ws/wss).
  'function px(u){if(typeof u!=="string"||!u)return u;if(u.charAt(0)==="/"&&u.slice(0,2)!=="//"){if(u.indexOf(P+"/")===0)return u;return P+u;}try{var a=new URL(u,location.href);var p=a.pathname||"/";var protoOk=a.protocol===location.protocol||a.protocol==="ws:"||a.protocol==="wss:";if(a.host===location.host&&protoOk&&p.indexOf(P+"/")!==0){a.pathname=P+p;return a.href;}}catch(e){}return u;}',
  'var of=window.fetch;window.fetch=function(i,init){if(typeof i==="string")i=px(i);else if(i&&typeof i.url==="string"){try{i=new Request(px(i.url),i);}catch(e){}}return of.call(this,i,init);};',
  'var oWS=window.WebSocket;window.WebSocket=class extends oWS{constructor(u,p){super(px(u),p);}};',
  'var oo=XMLHttpRequest.prototype.open;XMLHttpRequest.prototype.open=function(){arguments[1]=px(arguments[1]);return oo.apply(this,arguments);};',
  'if(window.EventSource){var oES=window.EventSource;window.EventSource=class extends oES{constructor(u,o){super(px(u),o);}};}',
  '["HTMLScriptElement","HTMLImageElement","HTMLLinkElement"].forEach(function(n){var C=window[n];if(!C)return;["src","href"].forEach(function(prop){var d=Object.getOwnPropertyDescriptor(C.prototype,prop);if(!d||!d.set)return;Object.defineProperty(C.prototype,prop,{get:d.get,set:function(v){d.set.call(this,px(v));}});});});',
  'var osa=Element.prototype.setAttribute;Element.prototype.setAttribute=function(n,v){if((n==="src"||n==="href")&&typeof v==="string")v=px(v);return osa.call(this,n,v);};',
  '})();</script>'
].join('');

const server = http.createServer((req, res) => {
  const pathname = pathnameOf(req.url);
  const candidate = req.method === 'GET' && isCandidatePath(pathname);

  const headers = {};
  for (const k of Object.keys(req.headers)) headers[k] = req.headers[k];
  if (candidate) headers['accept-encoding'] = 'identity';

  const upstreamReq = http.request({
    host: UPSTREAM_HOST,
    port: UPSTREAM_PORT,
    method: req.method,
    path: req.url,
    headers: headers,
  }, (upstreamRes) => {
    const contentType = upstreamRes.headers['content-type'] || '';
    const isHtml = /text\/html/i.test(contentType);
    const candidateHtml = candidate && isHtml && upstreamRes.statusCode === 200;

    if (!candidateHtml) {
      res.writeHead(upstreamRes.statusCode, upstreamRes.headers);
      upstreamRes.pipe(res);
      return;
    }

    const chunks = [];
    upstreamRes.on('data', (c) => chunks.push(c));
    upstreamRes.on('end', () => {
      const buf = Buffer.concat(chunks);
      const text = buf.toString('utf8');
      if (text.indexOf('"productName":"antigravity"') === -1 &&
          text.indexOf('"productName": "antigravity"') === -1 &&
          text.indexOf('jetski') === -1) {
        res.writeHead(upstreamRes.statusCode, upstreamRes.headers);
        res.end(buf);
        return;
      }

      const m = pathname.match(/^\/proxy\/(\d+)/);
      const prefix = m ? '/proxy/' + m[1] : '';

      let html = text;
      // Rewrite root-absolute HTML asset attributes (href/src) to prefixed paths.
      html = html.replace(/((?:href|src)\s*=\s*['"])\/(?!\/)/gi, '$1' + prefix + '/');
      // Inject shim right after <head ...>.
      html = html.replace(/<head\b[^>]*>/i, (tag) => tag + SHIM);

      const outBuf = Buffer.from(html, 'utf8');
      const outHeaders = {};
      for (const k of Object.keys(upstreamRes.headers)) outHeaders[k] = upstreamRes.headers[k];
      outHeaders['content-length'] = String(outBuf.length);
      delete outHeaders['transfer-encoding'];
      delete outHeaders['content-encoding'];
      res.writeHead(upstreamRes.statusCode, outHeaders);
      res.end(outBuf);
    });
    upstreamRes.on('error', (e) => {
      if (!res.headersSent) {
        res.statusCode = 502;
        res.end('Bad Gateway: ' + e.message);
      }
    });
  });

  upstreamReq.on('error', (e) => {
    if (!res.headersSent) {
      res.statusCode = 502;
      res.end('Bad Gateway: ' + e.message);
    }
  });

  req.pipe(upstreamReq);
});

server.on('upgrade', (req, socket, head) => {
  const upstreamSocket = net.connect(UPSTREAM_PORT, UPSTREAM_HOST, () => {
    let raw = req.method + ' ' + req.url + ' HTTP/' + req.httpVersion + '\r\n';
    for (const k of Object.keys(req.headers)) {
      raw += k + ': ' + req.headers[k] + '\r\n';
    }
    raw += '\r\n';
    upstreamSocket.write(raw);
    if (head && head.length) upstreamSocket.write(head);
    socket.pipe(upstreamSocket);
    upstreamSocket.pipe(socket);
  });
  upstreamSocket.on('error', () => { try { socket.destroy(); } catch (e) {} });
  socket.on('error', () => { try { upstreamSocket.destroy(); } catch (e) {} });
  socket.on('close', () => { try { upstreamSocket.destroy(); } catch (e) {} });
});

server.on('error', (e) => {
  console.error('proxy server error:', e);
  process.exit(1);
});

server.listen(LISTEN_PORT, LISTEN_HOST, () => {
  console.log('antigravity-proxy listening on ' + LISTEN_HOST + ':' + LISTEN_PORT + ' -> ' + UPSTREAM_HOST + ':' + UPSTREAM_PORT);
});
