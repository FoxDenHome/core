import { processEasySearch } from './easy.js';
import { firstPage, nextPage, prevPage, runSearch } from './search.js';

function onAll(selector: string, handler: () => void): void {
  for (const ele of document.querySelectorAll(selector)) {
    ele.addEventListener('click', handler);
  }
}

const easyInput = document.querySelector<HTMLInputElement>('#easy');
const queryInput = document.querySelector<HTMLTextAreaElement>('#query');
if (easyInput && queryInput) {
  easyInput.addEventListener('keyup', () => {
    queryInput.value = JSON.stringify(processEasySearch(easyInput.value), null, 2);
  });
}

onAll('#search', runSearch);
onAll('.page-first', firstPage);
onAll('.page-prev', prevPage);
onAll('.page-next', nextPage);
