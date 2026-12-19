interface SubmissionSource {
  id: number | string;
  title: string;
  description: string;
  file?: string;
  fileLocal?: string;
}

interface SearchHit {
  _source: SubmissionSource;
}

interface SearchResult {
  hits: SearchHit[];
  total: {
    relation: string;
    value: number;
  };
}

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null;
}

function isSubmissionSource(value: unknown): value is SubmissionSource {
  return (
    isRecord(value) &&
    (typeof value.id === 'number' || typeof value.id === 'string') &&
    typeof value.title === 'string' &&
    typeof value.description === 'string' &&
    (value.file === undefined || typeof value.file === 'string') &&
    (value.fileLocal === undefined || typeof value.fileLocal === 'string')
  );
}

function isSearchResult(value: unknown): value is SearchResult {
  return (
    isRecord(value) &&
    Array.isArray(value.hits) &&
    value.hits.every((hit: unknown) => isRecord(hit) && isSubmissionSource(hit._source)) &&
    isRecord(value.total) &&
    typeof value.total.relation === 'string' &&
    typeof value.total.value === 'number'
  );
}

const IMAGE_EXTENSIONS = new Set(['jpg', 'jpeg', 'png', 'gif', 'bmp', 'webp']);
const FLASH_EXTENSIONS = new Set(['swf', 'fla']);

let latestSearchHolder: symbol | undefined;

function getInput(id: string): HTMLInputElement | HTMLTextAreaElement {
  const input = document.querySelector<HTMLInputElement | HTMLTextAreaElement>(`#${id}`);
  if (!input) {
    throw new Error(`Missing input #${id}`);
  }
  return input;
}

function parseIntInput(id: string): number {
  // Not Number(): an empty field is NaN, as it always was, not 0
  // eslint-disable-next-line unicorn/prefer-number-coercion
  return Number.parseInt(getInput(id).value, 10);
}

function setClassText(className: string, text: string): void {
  for (const ele of document.querySelectorAll<HTMLElement>(`.${className}`)) {
    ele.textContent = text;
  }
}

function renderResult(hit: SearchHit): HTMLElement | undefined {
  const source = hit._source;
  const fileUrlLocal = source.fileLocal;
  const fileUrl = source.file;

  const resultElement = document.createElement('span');

  const link = document.createElement('a');
  link.href = `https://www.furaffinity.net/view/${String(source.id)}/`;
  link.target = '_blank';
  link.addEventListener('click', (e) => {
    e.stopPropagation();
    e.preventDefault();
    window.open(fileUrlLocal ?? fileUrl, '_blank');
  });
  resultElement.append(link);

  const titleText = `[TITLE]\n${source.title}\n\n[DESCRIPTION]\n${source.description}`;

  if (!fileUrlLocal) {
    const descExt = document.createElement('p');
    descExt.title = titleText;
    descExt.textContent = 'External content';
    link.append(descExt);
    return resultElement;
  }

  const ext = fileUrlLocal.split('.').pop() ?? '';
  if (IMAGE_EXTENSIONS.has(ext)) {
    const imgThumbnail = document.createElement('img');
    imgThumbnail.src = fileUrlLocal;
    imgThumbnail.width = 320;
    imgThumbnail.title = titleText;
    link.append(imgThumbnail);
  } else if (FLASH_EXTENSIONS.has(ext)) {
    const descFlash = document.createElement('p');
    descFlash.title = titleText;
    descFlash.textContent = 'Flash content';
    link.append(descFlash);
  } else {
    return undefined;
  }

  return resultElement;
}

async function asyncSearch(query: string, searchHolder: symbol, size: number, from: number): Promise<void> {
  if (size < 1 || size > 1000) {
    alert('Size must be between 1 and 1000');
  }
  if (from < 0) {
    alert('From must be greater than or equal to 0');
  }

  const res = await fetch(`/api/v1/submissions?size=${String(size)}&from=${String(from)}`, {
    body: query,
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
    },
  });
  if (searchHolder !== latestSearchHolder) {
    return;
  }
  const data: unknown = await res.json();
  if (searchHolder !== latestSearchHolder) {
    return;
  }
  if (res.status !== 200) {
    // The API answers errors as { error }; anything else is shown as is
    const error = isRecord(data) && typeof data.error === 'string' ? data.error : JSON.stringify(data);
    alert(`Search failed: ${error}`);
    return;
  }
  if (!isSearchResult(data)) {
    alert(`Search failed: unexpected response ${JSON.stringify(data)}`);
    return;
  }
  const result = data;

  const fromEnd = from + result.hits.length - 1;
  setClassText('result-total', `${result.total.relation} ${String(result.total.value)}`);
  setClassText('result-start', String(from));
  setClassText('result-end', String(fromEnd));

  const resultsElement = document.querySelector('#results');
  if (!resultsElement) {
    return;
  }
  resultsElement.replaceChildren(
    ...result.hits.map(renderResult).filter((rendered): rendered is HTMLElement => rendered !== undefined),
  );
}

function handleSearchDone(searchHolder: symbol): void {
  if (searchHolder !== latestSearchHolder) {
    return;
  }
  latestSearchHolder = undefined;
  document.title = 'Idle - FADumper';
}

function handleSearchStart(): symbol {
  document.title = 'Searching... - FADumper';
  const searchHolder = Symbol('SearchHolder');
  latestSearchHolder = searchHolder;
  return searchHolder;
}

function handleSearchError(err: unknown): void {
  alert(`Search error:\n${String(err)}`);
  console.error('Search error', err);
}

export function runSearch(): void {
  const query = getInput('query').value;
  const searchHolder = handleSearchStart();
  void asyncSearch(query, searchHolder, parseIntInput('size'), parseIntInput('from'))
    .catch(handleSearchError)
    .then(() => {
      handleSearchDone(searchHolder);
    });
}

export function firstPage(): void {
  getInput('from').value = '0';
  runSearch();
}

export function prevPage(): void {
  const from = parseIntInput('from');
  const size = parseIntInput('size');
  getInput('from').value = String(Math.max(0, from - size));
  runSearch();
}

export function nextPage(): void {
  const from = parseIntInput('from');
  const size = parseIntInput('size');
  getInput('from').value = String(from + size);
  runSearch();
}
