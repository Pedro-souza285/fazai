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
  const chromeApi = globalThis.chrome;
  const wake = () => startWorker(chromeApi);
  chromeApi.runtime.onStartup?.addListener?.(wake);
  chromeApi.runtime.onInstalled?.addListener?.(wake);
  startWorker(chromeApi);
}
