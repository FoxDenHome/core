const user = process.env.FOXCAVES_USERNAME;
const pass = process.env.FOXCAVES_API_KEY;

const LINK_EXPIRY = 30 * 24 * 60 * 60 * 1000; // 30 days in milliseconds

// What foxCaves' POST /api/v1/links answers: the link, or an error
interface LinkResponse {
    url: string;
    message?: string;
}

async function shorten(url: string): Promise<string> {
    const expiryDate = new Date(Date.now() + LINK_EXPIRY);

    const res = await ngx.fetch('https://foxcav.es/api/v1/links', {
        method: 'POST',
        headers: {
            'Content-Type': 'application/json',
            'Authorization': 'Basic ' + btoa(`${user}:${pass}`),
        },
        body: JSON.stringify({ target: url, expires_at: expiryDate.toISOString() }),
    });
    const data = (await res.json()) as LinkResponse;
    if (!res.ok) {
        throw new Error(`Error shortening URL: ${data.message || res.statusText}`);
    }
    return data.url;
}

async function create(r: NginxHTTPRequest): Promise<void> {
    r.headersOut['Content-Type'] = 'text/plain';
    try {
        const target = decodeURIComponent(r.variables.arg_v || '');
        if (!target) {
            r.return(400, "Missing or empty 'v' parameter");
            return;
        }

        const shortUrl = await shorten(`${r.variables.scheme}://${r.variables.host}/circuitjs.html${target}`);
        r.return(200, shortUrl);
    } catch (e) {
        r.error(`Failed to shorten URL: ${(e instanceof Error && e.stack) || e}`);
        r.return(500, 'Internal Server Error');
    }
}

export default {
    create,
};
