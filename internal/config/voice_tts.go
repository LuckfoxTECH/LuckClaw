package config

import "strings"

// EdgeTTSArgs builds the CLI arguments shared by one-shot and device voice.
func (v VoiceConfig) EdgeTTSArgs(text, outputPath string) []string {
	voice := strings.TrimSpace(v.EdgeTTSVoice)
	language := "en"
	if looksVietnamese(text) {
		language = "vi"
	}
	for key, candidate := range v.EdgeTTSVoices {
		key = strings.ToLower(strings.TrimSpace(key))
		if key == language || strings.SplitN(key, "-", 2)[0] == language {
			if strings.TrimSpace(candidate) != "" {
				voice = strings.TrimSpace(candidate)
				break
			}
		}
	}
	args := []string{"--voice", voice, "--text", text}
	if pitch := strings.TrimSpace(v.EdgeTTSPitch); pitch != "" {
		// Use --name=value because argparse may treat values such as -13% as
		// another option when they are passed as a separate argv element.
		args = append(args, "--pitch="+pitch)
	}
	if rate := strings.TrimSpace(v.EdgeTTSRate); rate != "" {
		args = append(args, "--rate="+rate)
	}
	return append(args, "--write-media", outputPath)
}

func looksVietnamese(text string) bool {
	return strings.ContainsAny(text, "ăâđêôơưĂÂĐÊÔƠƯáàảãạấầẩẫậắằẳẵặéèẻẽẹếềểễệíìỉĩịóòỏõọốồổỗộớờởỡợúùủũụứừửữựýỳỷỹỵÁÀẢÃẠẤẦẨẪẬẮẰẲẴẶÉÈẺẼẸẾỀỂỄỆÍÌỈĨỊÓÒỎÕỌỐỒỔỖỘỚỜỞỠỢÚÙỦŨỤỨỪỬỮỰÝỲỶỸỴ")
}
