import {copyFile, mkdir} from 'node:fs/promises';
import {fileURLToPath} from 'node:url';

const postman = new URL('../../postman/', import.meta.url);
const studioData = new URL('../dist/data/', import.meta.url);

await mkdir(fileURLToPath(studioData), {recursive: true});
await copyFile(new URL('./Livestream_App.postman_collection.json', postman), new URL('./collection.json', studioData));
await copyFile(new URL('./Livestream_Local.postman_environment.json', postman), new URL('./environment.json', studioData));
await copyFile(new URL('./fixtures/avatar.png', postman), new URL('./avatar.png', studioData));
process.stdout.write('Synced Postman assets to testing/teststudio/dist/data/\n');
