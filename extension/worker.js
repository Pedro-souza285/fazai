import { dispatch } from './commands.js';
import { createNativeTransport } from './worker-transport.js';

let activeWorker = null;

export function createWorker(chromeApi, options = {}) {
  return createNativeTransport({
    chrome: chromeApi,
    dispatch,
    ...options,
  });
}

export function startWorker(chromeApi, options = {}) {
  if (!activeWorker) activeWorker = createWorker(chromeApi, options);
  activeWorker.start();
  return activeWorker;
}

if (globalThis.chrome?.runtime?.id) {
  startWorker(globalThis.chrome);
}
