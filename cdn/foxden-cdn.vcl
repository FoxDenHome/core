sub vcl_recv { 
#FASTLY recv

  unset req.http.resp-body;
  unset req.http.resp-meta;
  unset req.http.resp-tmp;

  # VPN provisioning blobs, managed by foxden-vpn-portal
  if (req.url.path ~ "^/vpn/peers/") {
    set req.http.resp-body = table.lookup(vpn_peers, req.url.path);
    if (req.http.resp-body) {
      set req.http.resp-meta:content-type = "application/octet-stream";
      error 200;
    }
  }

  set req.http.resp-body = table.lookup(static_root, req.url.path);
  if (req.http.resp-body) {
    set req.http.resp-tmp = table.lookup(static_root, req.url.path + ".meta");
    if (req.http.resp-tmp) {
      set req.http.resp-meta = digest.base64_decode(req.http.resp-tmp);
    }
    set req.http.resp-tmp = req.http.resp-meta:status;
    if (req.http.resp-tmp) {
      error std.atoi(req.http.resp-tmp);
    }
    error 200;
  }

  if (req.url.path == "/ip") {
    set req.http.resp-body = digest.base64(client.ip + LF);
    error 200;
  }

  if (req.url.path == "/connection.json") {
    set req.http.resp-meta:content-type = "application/json";
    set req.http.resp-body = digest.base64({"{
  "ip": ""} + json.escape(client.ip) + {"",
  "transport": ""} + json.escape(transport.type) + if(req.is_ssl, {"",
  "tls": {
    "version": ""} + json.escape(tls.client.protocol) + {"",
    "cipher": ""} + json.escape(tls.client.cipher) + {""
  }"}, "%22") + {"
}"} + LF);
    error 200;
  }

  # SuperBrick's game and sounds, from bricks.doridian.net: the only paths
  # that go to the backend. Each build has its own, so what's there never
  # changes
  if (req.http.host == "cdn.foxden.network" && req.url.path ~ "^/(game|sounds)/") {
    if (req.method == "FASTLYPURGE") {
      set req.http.Fastly-Purge-Requires-Auth = "1";
      return(lookup);
    }
    if (req.method != "HEAD" && req.method != "GET") {
      error 405;
    }
    # What's asked for with a query is the same file
    set req.url = req.url.path;
    # The backend has them in Brotli, which Fastly would ask it for as gzip.
    # (From another Fastly location it's been through here already)
    if (req.http.Fastly-Orig-Accept-Encoding ~ "\bbr\b" || req.http.Accept-Encoding ~ "\bbr\b") {
      set req.http.Accept-Encoding = "br";
    } else {
      unset req.http.Accept-Encoding;
    }
    unset req.http.Cookie;
    unset req.http.Authorization;
    return(lookup);
  }

  set req.http.resp-body = digest.base64("Not found" + LF);
  error 404;
}

sub vcl_hash {
  set req.hash += req.url;
  set req.hash += req.http.host;
#FASTLY hash
  return(hash);
}

sub vcl_hit {
#FASTLY hit
  return(deliver);
}

sub vcl_miss {
#FASTLY miss
  return(fetch);
}

sub vcl_pass {
#FASTLY pass
  return(pass);
}

sub vcl_fetch {
#FASTLY fetch
  # Kept for as long as the backend says. Anything else (missing, broken) is
  # asked for again
  if (beresp.status != 200 || beresp.http.Cache-Control !~ "max-age") {
    return(pass);
  }
  return(deliver);
}

sub vcl_error {
#FASTLY error

  if (!req.http.resp-body) {
    return(deliver);
  }

  set obj.http.Content-Type = "text/plain";
  set obj.http.Cache-Control = "no-store";
  set obj.http.Access-Control-Allow-Origin = "*";
  unset obj.http.Retry-After;

  if (req.http.resp-meta) {
    set obj.http.Content-Type = req.http.resp-meta:content-type;
  }

  synthetic.base64 req.http.resp-body;
  return(deliver);
}

sub vcl_deliver {
#FASTLY deliver

  # Unset headers that Fastly set that makes no sense in edge-only scenarios
  unset resp.http.X-Cache-Hits;
  unset resp.http.X-Cache;

  return(deliver);
}

sub vcl_log {
#FASTLY log
}
