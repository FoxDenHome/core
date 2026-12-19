type QueryClause = Record<string, unknown>;

interface BoolQuery {
  bool: {
    must: QueryClause[];
    must_not: QueryClause[];
  };
}

const SEARCH_FIELDS = ['title', 'tags', 'description', 'createdBy', 'createdByUsername', 'descriptionRefersToUsers'];

function parseTerms(valStr: string): string[] {
  const terms: string[] = [];

  const addTerm = (term: string) => {
    const trimmed = term.trim();
    if (!trimmed) {
      return;
    }
    terms.push(trimmed);
  };

  let i = 0;
  while (i < valStr.length) {
    const nextSpace = valStr.indexOf(' ', i);
    const nextQuote = valStr.indexOf('"', i);
    if (nextQuote !== -1 && (nextSpace === -1 || nextQuote < nextSpace)) {
      if (nextQuote > i) {
        addTerm(valStr.slice(i, nextQuote));
      }
      const quoteEnd = valStr.indexOf('"', nextQuote + 1);
      if (quoteEnd === -1) {
        addTerm(valStr.slice(nextQuote + 1));
        break;
      }
      i = quoteEnd + 1;
      addTerm(valStr.slice(nextQuote + 1, quoteEnd));
    } else if (nextSpace === -1) {
      addTerm(valStr.slice(i));
      break;
    } else {
      addTerm(valStr.slice(i, nextSpace));
      i = nextSpace + 1;
    }
  }

  return terms;
}

function termToQuery(query: BoolQuery, term: string, negate: boolean): void {
  if (term.startsWith('-')) {
    termToQuery(query, term.slice(1), true);
    return;
  }

  const isWildcard = term.includes('*');

  const termQueryBool: QueryClause[] = SEARCH_FIELDS.map((field) =>
    isWildcard ? { wildcard: { [field]: { value: term } } } : { match: { [field]: term } },
  );

  if (negate) {
    query.bool.must_not.push(...termQueryBool);
  } else {
    query.bool.must.push({
      bool: {
        should: termQueryBool,
      },
    });
  }
}

export function processEasySearch(valStr: string): BoolQuery {
  const query: BoolQuery = {
    bool: {
      must: [
        {
          term: {
            downloaded: true,
          },
        },
      ],
      must_not: [
        {
          term: {
            external: true,
          },
        },
      ],
    },
  };
  for (const term of parseTerms(valStr)) {
    termToQuery(query, term, false);
  }
  return query;
}
