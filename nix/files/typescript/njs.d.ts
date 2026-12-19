// The parts of nginx's njs (https://nginx.org/en/docs/njs/reference.html) our js_content
// handlers use.

type NjsHeaders = Record<string, string | string[] | undefined>;

interface NginxSubrequestOptions {
  method?: string;
  args?: string;
  body?: string;
  detached?: boolean;
}

interface NginxHTTPRequest {
  readonly method: string;
  readonly status: number;
  readonly responseText: string;
  readonly headersOut: NjsHeaders;
  readonly variables: Record<string, string | undefined>;
  subrequest(uri: string, options?: NginxSubrequestOptions): Promise<NginxHTTPRequest>;
  return(status: number, body?: string): void;
  error(message: string): void;
}

interface NgxFetchOptions {
  method?: string;
  headers?: Record<string, string>;
  body?: string;
}

interface NgxResponse {
  readonly ok: boolean;
  readonly status: number;
  readonly statusText: string;
  json(): Promise<unknown>;
  text(): Promise<string>;
}

declare const ngx: {
  fetch(url: string, options?: NgxFetchOptions): Promise<NgxResponse>;
};

declare const process: {
  readonly env: Record<string, string | undefined>;
};

declare function btoa(data: string): string;
