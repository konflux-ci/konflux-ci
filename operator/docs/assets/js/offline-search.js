// Adapted from code by Matt Walters https://www.mattwalters.net/posts/2018-03-28-hugo-and-lunr/

(function () {
  'use strict';

  function ready(fn) {
    if (document.readyState !== 'loading') {
      fn();
    } else {
      document.addEventListener('DOMContentLoaded', fn);
    }
  }

  ready(function () {
    const searchInputs = Array.from(
      document.querySelectorAll('.td-search input'),
    );
    if (searchInputs.length === 0) {
      return;
    }

    //
    // Register handlers
    //

    searchInputs.forEach((input) => {
      input.addEventListener('change', () => {
        render(input);

        // Hide keyboard on mobile browser
        input.blur();
      });

      // Prevent reloading page by enter key on sidebar search.
      const form = input.closest('form');
      if (form) {
        form.addEventListener('submit', (e) => {
          e.preventDefault();
          e.stopPropagation();
        });
      }
    });

    //
    // Lunr
    //

    let idx = null; // Lunr index
    let indexLoadFailed = false;
    const resultDetails = new Map(); // Will hold the data for the search results (titles, summaries, and body)

    // Request the JSON data file that is created by Hugo's build process
    const indexSrc = searchInputs[0].dataset.offlineSearchIndexJsonSrc;
    fetch(indexSrc)
      .then((response) => {
        if (!response.ok) {
          throw new Error(`HTTP status ${response.status}`);
        }
        return response.json();
      })
      .then((data) => {
        idx = lunr(function () {
          this.ref('ref');
          this.metadataWhitelist = ['position'];

          // If you added more searchable fields to the search index, list them here.
          this.field('title', { boost: 5 });
          this.field('categories', { boost: 3 });
          this.field('tags', { boost: 3 });
          this.field('description', { boost: 2 });
          this.field('body');

          data.forEach((doc) => {
            this.add(doc);

            resultDetails.set(doc.ref, {
              title: doc.title,
              excerpt: doc.excerpt,
              body: doc.body || '',
            });
          });
        });

        searchInputs.forEach((input) => {
          input.dispatchEvent(new Event('change', { bubbles: true }));
        });
      })
      .catch((error) => {
        indexLoadFailed = true;
        console.error(
          `[offline-search] Failed to load search index from "${indexSrc}": ${error}`,
        );
        searchInputs.forEach((input) => {
          if (input.value !== '') {
            input.dispatchEvent(new Event('change', { bubbles: true }));
          }
        });
      });

    //
    // Extract a contextual snippet from `body` centred on the first match position.
    // Falls back to a plain string search if Lunr position metadata is unavailable.
    //
    function buildSnippet(body, matchData, searchQuery, targetInput) {
      if (!body) return '';

      // Try to find the match position from Lunr metadata
      let pos = -1;
      const metadata = matchData && matchData.metadata;
      if (metadata) {
        for (const term of Object.keys(metadata)) {
          if (
            metadata[term].body &&
            metadata[term].body.position &&
            metadata[term].body.position.length > 0
          ) {
            pos = metadata[term].body.position[0][0];
            break;
          }
        }
      }

      // Fallback: plain text search
      if (pos === -1) {
        const tokens = lunr.tokenizer(searchQuery.toLowerCase());
        for (const token of tokens) {
          const matchIdx = body.toLowerCase().indexOf(token.toString());
          if (matchIdx !== -1) {
            pos = matchIdx;
            break;
          }
        }
      }

      // If the match is only in the title/description/tags (not body), return null
      // so the caller can fall back to doc.excerpt instead of showing an unrelated body slice.
      if (pos === -1) return null;

      // Respect offlineSearchSummaryLength from config.yaml; split evenly around the match
      const summaryLength =
        parseInt(targetInput.dataset.offlineSearchSummaryLength, 10) || 70;
      const snippetRadius = Math.floor(summaryLength / 2);
      const start = Math.max(0, pos - snippetRadius);
      const end = Math.min(body.length, pos + snippetRadius);
      let snippet = body.slice(start, end).replace(/\s+/g, ' ').trim();

      if (start > 0) snippet = '\u2026' + snippet;
      if (end < body.length) snippet = snippet + '\u2026';

      return snippet;
    }

    //
    // Append `snippet` into `container`, wrapping every matched query term in a <mark> element.
    // Uses DOM text nodes so any `<`/`>` in page content cannot be interpreted as HTML.
    //
    function appendHighlightedSnippet(container, snippet, searchQuery) {
      const tokens = [
        ...new Set(
          lunr
            .tokenizer(searchQuery.toLowerCase())
            .map((t) => t.toString().replace(/[.*+?^${}()|[\]\\]/g, '\\$&'))
            .filter(Boolean),
        ),
      ].sort((a, b) => b.length - a.length);
      if (!tokens.length) {
        container.textContent = snippet;
        return;
      }

      const pattern = new RegExp('(' + tokens.join('|') + ')', 'gi');
      let lastIndex = 0;
      let match;
      while ((match = pattern.exec(snippet)) !== null) {
        if (match[0].length === 0) {
          pattern.lastIndex++;
          continue;
        }
        if (match.index > lastIndex) {
          container.appendChild(
            document.createTextNode(snippet.slice(lastIndex, match.index)),
          );
        }
        const mark = document.createElement('mark');
        mark.textContent = match[0];
        container.appendChild(mark);
        lastIndex = pattern.lastIndex;
      }
      if (lastIndex < snippet.length) {
        container.appendChild(
          document.createTextNode(snippet.slice(lastIndex)),
        );
      }
    }

    const render = (targetInput) => {
      //
      // Dispose existing popover
      //

      {
        const popover = bootstrap.Popover.getInstance(targetInput);
        if (popover !== null) {
          popover.dispose();
        }
      }

      //
      // Search
      //

      const searchQuery = targetInput.value;
      if (searchQuery === '') {
        return;
      }

      if (indexLoadFailed) {
        const errHtml = document.createElement('div');
        const errMsg = document.createElement('p');
        errMsg.textContent =
          'Search index failed to load. Please try reloading the page.';
        errHtml.appendChild(errMsg);
        const popover = new bootstrap.Popover(targetInput, {
          content: errHtml,
          html: true,
          customClass: 'td-offline-search-results',
          placement: 'bottom',
        });
        popover.show();
        return;
      }

      if (idx === null) {
        return;
      }

      const maxResults = parseInt(
        targetInput.dataset.offlineSearchMaxResults,
        10,
      );

      const results = idx
        .query((q) => {
          const tokens = lunr.tokenizer(searchQuery.toLowerCase());
          tokens.forEach((token) => {
            const queryString = token.toString();
            q.term(queryString, {
              boost: 100,
            });
            q.term(queryString, {
              wildcard:
                lunr.Query.wildcard.LEADING | lunr.Query.wildcard.TRAILING,
              boost: 10,
            });
            q.term(queryString, {
              editDistance: 2,
            });
          });
        })
        .slice(0, Number.isNaN(maxResults) ? undefined : maxResults);

      //
      // Make result html
      //

      const html = document.createElement('div');

      const header = document.createElement('div');
      Object.assign(header.style, {
        display: 'flex',
        justifyContent: 'space-between',
        marginBottom: '1em',
      });

      const headerTitle = document.createElement('span');
      headerTitle.textContent = 'Search results';
      headerTitle.style.fontWeight = 'bold';

      const closeButton = document.createElement('span');
      closeButton.classList.add('td-offline-search-results__close-button');

      header.append(headerTitle, closeButton);
      html.append(header);

      const searchResultBody = document.createElement('div');
      Object.assign(searchResultBody.style, {
        maxHeight: `calc(100vh - ${
          targetInput.getBoundingClientRect().top + 180
        }px)`,
        overflowY: 'auto',
      });
      html.append(searchResultBody);

      if (results.length === 0) {
        const noResults = document.createElement('p');
        noResults.textContent = `No results found for query "${searchQuery}"`;
        searchResultBody.append(noResults);
      } else {
        results.forEach((r) => {
          const doc = resultDetails.get(r.ref);
          const href =
            searchInputs[0].dataset.offlineSearchBaseHref +
            r.ref.replace(/^\//, '');

          const entry = document.createElement('div');
          entry.classList.add('mt-4');

          const entryRef = document.createElement('small');
          entryRef.classList.add('d-block', 'text-body-secondary');
          entryRef.textContent = r.ref;

          const entryLink = document.createElement('a');
          entryLink.classList.add('d-block');
          entryLink.style.fontSize = '1.2rem';
          entryLink.href = href;
          entryLink.textContent = doc.title;

          entry.append(entryRef, entryLink);

          // Build a contextual snippet centred on the match and highlight terms
          const snippet = buildSnippet(
            doc.body,
            r.matchData,
            searchQuery,
            targetInput,
          );
          if (snippet) {
            const entryBody = document.createElement('p');
            entryBody.classList.add('td-search-result__body');
            entryBody.style.fontSize = '0.9rem';
            entryBody.style.color = 'var(--bs-secondary-color)';
            appendHighlightedSnippet(entryBody, snippet, searchQuery);
            entry.append(entryBody);
          } else {
            const entryExcerpt = document.createElement('p');
            entryExcerpt.textContent = doc.excerpt;
            entry.append(entryExcerpt);
          }

          searchResultBody.append(entry);
        });
      }

      targetInput.addEventListener(
        'shown.bs.popover',
        () => {
          document
            .querySelectorAll('.td-offline-search-results__close-button')
            .forEach((button) => {
              button.addEventListener('click', () => {
                targetInput.value = '';
                targetInput.dispatchEvent(
                  new Event('change', { bubbles: true }),
                );
              });
            });
        },
        { once: true },
      );

      const popover = new bootstrap.Popover(targetInput, {
        content: html,
        html: true,
        customClass: 'td-offline-search-results',
        placement: 'bottom',
      });
      popover.show();
    };
  });
})();
