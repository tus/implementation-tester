import { createReadStream } from 'node:fs'
import { PassThrough } from 'node:stream'
import { pathToFileURL } from 'node:url'

const load = (file) => import(pathToFileURL(`${process.argv[2]}/lib.esm/node/${file}`))
const { Upload } = await load('index.js')
const { FileUrlStorage } = await load('FileUrlStorage.js')
const env = process.env
const retryDelays = env.RETRY_DELAYS.split(',').filter(Boolean).map(Number)

// Every callback is printed when it comes, and the process ends by itself.
const success = (url) => console.log(`success ${url}`)
const error = (err) => {
  console.error(err)
  console.log('error')
}

if (env.TERMINATE) {
  Upload.terminate(env.UPLOAD_URL, { retryDelays }).then(() => success(env.UPLOAD_URL), error)
} else {
  const file = createReadStream(env.FILE)
  // The client would use the path of a file stream. Another stream has none.
  const upload = new Upload(env.DEFER_LENGTH === 'stream' ? file.pipe(new PassThrough()) : file, {
    endpoint: env.ENDPOINT,
    uploadUrl: env.UPLOAD_URL || null,
    chunkSize: Number(env.REQUEST_SIZE) || Number.POSITIVE_INFINITY,
    retryDelays,
    metadata: Object.fromEntries(new URLSearchParams(env.METADATA)),
    uploadDataDuringCreation: Boolean(env.CREATION_WITH_UPLOAD),
    uploadLengthDeferred: Boolean(env.DEFER_LENGTH),
    parallelUploads: Number(env.PARALLEL) || 1,
    ...(env.STORE && { urlStorage: new FileUrlStorage(env.STORE) }),
    onSuccess: () => success(upload.url),
    onError: error,
  })
  if (env.STORE) {
    const [previous] = await upload.findPreviousUploads()
    if (previous) upload.resumeFromPreviousUpload(previous)
  }
  upload.start()
}
