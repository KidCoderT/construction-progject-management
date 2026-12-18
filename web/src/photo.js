// Shrinks a photo before upload: at most 2000 px on its long side, as JPEG, so
// it is small on mobile data and an iPhone HEIC becomes a type the server takes.
// PDFs, GIFs (animation), SVGs and anything the browser can't decode go as they are.
const MAX_SIDE = 2000;
const SERVER_TYPES = ['image/jpeg', 'image/png', 'image/webp'];

export async function shrinkImage(file) {
  const heic = /\.(heic|heif)$/i.test(file.name);
  if ((!file.type.startsWith('image/') && !heic) || file.type === 'image/gif' || file.type === 'image/svg+xml') return file;
  const url = URL.createObjectURL(file);
  try {
    // An <img> applies the EXIF orientation, and drawing it keeps that, so
    // the JPEG comes out upright without its EXIF block.
    const image = new Image();
    image.src = url;
    await image.decode();
    const scale = Math.min(1, MAX_SIDE / Math.max(image.naturalWidth, image.naturalHeight));
    const canvas = document.createElement('canvas');
    canvas.width = Math.round(image.naturalWidth * scale);
    canvas.height = Math.round(image.naturalHeight * scale);
    const context = canvas.getContext('2d');
    context.fillStyle = '#fff'; // JPEG has no transparency
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.drawImage(image, 0, 0, canvas.width, canvas.height);
    const blob = await new Promise((resolve) => { canvas.toBlob(resolve, 'image/jpeg', 0.82); });
    // A small PNG or WebP can be smaller than its JPEG; keep it then.
    if (!blob || (scale === 1 && SERVER_TYPES.includes(file.type) && blob.size >= file.size)) return file;
    return new File([blob], `${file.name.replace(/\.[^.]*$/, '') || 'photo'}.jpg`, { type: 'image/jpeg', lastModified: file.lastModified });
  } catch {
    return file; // can't decode here (e.g. HEIC outside Safari): the server decides
  } finally {
    URL.revokeObjectURL(url);
  }
}
