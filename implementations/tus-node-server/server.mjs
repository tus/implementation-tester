import { pathToFileURL } from 'node:url'

const [source, directory] = process.argv.slice(2)
const load = (name) => import(pathToFileURL(`${source}/packages/${name}/dist/index.js`))
const { Server } = await load('server')
const { FileStore } = await load('file-store')

const server = new Server({
  path: '/files',
  maxSize: Number(process.env.MAX_SIZE),
  datastore: new FileStore({
    directory,
    expirationPeriodInMilliseconds: Number(process.env.EXPIRE_MS),
  }),
})
const listener = server.listen({ host: '127.0.0.1', port: 0 }, () => {
  console.log(`http://127.0.0.1:${listener.address().port}/files`)
})
