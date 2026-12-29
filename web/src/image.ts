import { MAX_CLIP_SIZE, type Bytes } from "./protocol.ts";

const MAX_SIDE = 4096; // phones limit the size of a canvas

/**
 * Converts an image to PNG, the only format every clipboard takes. As PNG a
 * photo can be over the limit, so it is scaled down until it fits.
 */
export async function toPng(image: Blob): Promise<Bytes> {
  if (image.type === "image/png" && image.size <= MAX_CLIP_SIZE) return bytes(image);
  const bitmap = await createImageBitmap(image);
  let scale = Math.min(1, MAX_SIDE / Math.max(bitmap.width, bitmap.height));
  for (;;) {
    const png = await render(bitmap, scale);
    if (png.size <= MAX_CLIP_SIZE) return bytes(png);
    // The size grows with the number of pixels. Aim a little under the limit.
    scale *= Math.sqrt(MAX_CLIP_SIZE / png.size) * 0.9;
  }
}

const bytes = async (b: Blob) => new Uint8Array(await b.arrayBuffer());

async function render(bitmap: ImageBitmap, scale: number): Promise<Blob> {
  const canvas = document.createElement("canvas");
  canvas.width = Math.max(1, Math.round(bitmap.width * scale));
  canvas.height = Math.max(1, Math.round(bitmap.height * scale));
  canvas.getContext("2d")!.drawImage(bitmap, 0, 0, canvas.width, canvas.height);
  const png = await new Promise<Blob | null>((resolve) => canvas.toBlob(resolve, "image/png"));
  if (!png) throw new Error("Could not convert the image to PNG.");
  return png;
}
