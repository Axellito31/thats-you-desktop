"""034-native-image-util-managed."""
from pipeline.game_edits import *  # noqa: F401,F403

# NativeImageUtil is a PS4 native plugin; the PC build has no such DLL so every call throws.
# Crop/Rescale are simple byte-buffer operations: a managed implementation is equivalent.
CODE = """public class NativeImageUtil
{
	public static int Crop(byte[] img, uint pixelSizeBytes, uint imgWidth, uint imgHeight, uint x, uint y, uint newWidth, uint newHeight)
	{
		if (img == null || x + newWidth > imgWidth || y + newHeight > imgHeight)
		{
			return -1;
		}
		long rowBytes = (long)newWidth * pixelSizeBytes;
		long srcRow = (long)imgWidth * pixelSizeBytes;
		if (rowBytes < 0 || (y + newHeight) * srcRow > img.Length)
		{
			return -1;
		}
		for (uint row = 0; row < newHeight; row++)
		{
			long src = ((long)(y + row) * imgWidth + x) * pixelSizeBytes;
			long dst = (long)row * rowBytes;
			if (src != dst)
			{
				System.Buffer.BlockCopy(img, (int)src, img, (int)dst, (int)rowBytes);
			}
		}
		return 0;
	}

	public static int Rescale(byte[] img, uint imgWidth, uint imgHeight, uint scaledWidth, uint scaledHeight)
	{
		if (img == null || imgWidth == 0u || imgHeight == 0u || scaledWidth == 0u || scaledHeight == 0u)
		{
			return -1;
		}
		long pixelSize = img.Length / ((long)imgWidth * imgHeight);
		if (pixelSize <= 0 || (long)imgWidth * imgHeight * pixelSize != img.Length)
		{
			return -1;
		}
		byte[] src = new byte[img.Length];
		System.Buffer.BlockCopy(img, 0, src, 0, img.Length);
		for (uint row = 0; row < scaledHeight; row++)
		{
			uint srcY = row * imgHeight / scaledHeight;
			for (uint col = 0; col < scaledWidth; col++)
			{
				uint srcX = col * imgWidth / scaledWidth;
				long s = ((long)srcY * imgWidth + srcX) * pixelSize;
				long d = ((long)row * scaledWidth + col) * pixelSize;
				if (d + pixelSize > img.Length)
				{
					return -1;
				}
				System.Buffer.BlockCopy(src, (int)s, img, (int)d, (int)pixelSize);
			}
		}
		return 0;
	}
}
"""

STEPS = [
    File("Assets/Scripts/Assembly-CSharp/NativeImageUtil.cs", [ReplaceText(CODE)]),
]

RECIPE = Recipe("034-native-image-util-managed", STEPS)
