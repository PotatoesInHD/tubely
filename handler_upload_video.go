package main

import (
	"bytes"
	"context"
	"crypto/rand"

	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/bootdotdev/learn-file-storage-s3-golang-starter/internal/auth"
	"github.com/bootdotdev/learn-file-storage-s3-golang-starter/internal/database"
	"github.com/google/uuid"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"strings"
	"time"
)

func (cfg *apiConfig) handlerUploadVideo(w http.ResponseWriter, r *http.Request) {

	videoIDString := r.PathValue("videoID")
	videoID, err := uuid.Parse(videoIDString)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Invalid ID", err)
		return
	}
	token, err := auth.GetBearerToken(r.Header)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't find JWT", err)
		return
	}
	userID, err := auth.ValidateJWT(token, cfg.jwtSecret)
	if err != nil {
		respondWithError(w, http.StatusUnauthorized, "Couldn't validate JWT", err)
		return
	}
	fmt.Println("uploading video", videoID, "by user", userID)

	videoData, err := cfg.db.GetVideo(videoID)
	if videoData.UserID != userID {
		respondWithError(w, http.StatusUnauthorized, "Incorrect User ID", err)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 10<<30)
	file, header, err := r.FormFile("video")
	if err != nil {
		var maxErr *http.MaxBytesError
		// max bytes reader error returns err as *http.MaxBytesError
		if errors.As(err, &maxErr) {
			respondWithError(w, http.StatusRequestEntityTooLarge, "file too big", err)
			return
		}
		respondWithError(w, http.StatusBadRequest, "Unable to parse form file", err)
		return
	}
	defer file.Close()

	mediaType, _, err := mime.ParseMediaType(header.Header.Get("Content-Type"))
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "err parsing media type", err)
		return
	}
	if mediaType != "video/mp4" {
		respondWithError(w, http.StatusBadRequest, "invalid media type", err)
		return
	}

	tempFile, err := os.CreateTemp("", "tubely-upload.mp4")
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error copying temp file", err)
		return
	}
	defer os.Remove(tempFile.Name())
	defer tempFile.Close()

	_, err = io.Copy(tempFile, file)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to create file copy", err)
		return
	}
	_, err = tempFile.Seek(0, io.SeekStart)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to reset temp file pointer", err)
		return
	}

	fastStartTempFilePath, err := processVideoForFastStart(tempFile.Name())
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to process video fast start", err)
		return
	}
	fastStartFile, err := os.Open(fastStartTempFilePath)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error opening faststart file", err)
		return
	}
	defer os.Remove(fastStartFile.Name())
	defer fastStartFile.Close()

	orientation, err := getVideoAspectRatio(fastStartFile.Name())
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error getting reading ratio", err)
		return
	}

	fileExt := strings.Split(mediaType, "/")[1]
	randBytes := make([]byte, 32)
	rand.Read(randBytes)
	randString := base64.RawURLEncoding.EncodeToString(randBytes)
	// adds slashes to the key.
	key := path.Join(orientation, randString+"."+fileExt)

	s3params := s3.PutObjectInput{
		Bucket:      &cfg.s3Bucket,
		Key:         &key,
		Body:        fastStartFile,
		ContentType: &mediaType,
	}

	_, err = cfg.s3Client.PutObject(r.Context(), &s3params)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "error uploading video", err)
		return
	}

	/* 	newURL := fmt.Sprintf(
		"https://%s.s3.%s.amazonaws.com/%s",
		cfg.s3Bucket,
		cfg.s3Region,
		key,
	) */

	urlBucketKeyCombo := cfg.s3Bucket + "," + key
	videoData.VideoURL = &urlBucketKeyCombo
	fmt.Println(videoData.VideoURL)
	if err := cfg.db.UpdateVideo(videoData); err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable to update url", err)
		return
	}

	preSignedVideoData, err := cfg.dbVideoToSignedVideo(videoData)
	if err != nil {
		respondWithError(w, http.StatusBadRequest, "Unable get presigned url", err)
		return
	}

	respondWithJSON(w, http.StatusOK, preSignedVideoData)
}

func getVideoAspectRatio(filePath string) (string, error) {
	execCmd := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", filePath)
	var b bytes.Buffer
	execCmd.Stdout = &b
	err := execCmd.Run()
	if err != nil {
		return "", err
	}

	type Streams struct {
		Width  int `json:"width,omitempty"`
		Height int `json:"height,omitempty"`
	}
	type Root struct {
		Streams []Streams `json:"streams,omitempty"`
	}

	data := Root{}
	if err := json.Unmarshal(b.Bytes(), &data); err != nil {
		return "", err
	}
	var aspectRatio int
	if data.Streams[0].Width != 0 {
		aspectRatio = (data.Streams[0].Width * 16) / data.Streams[0].Height
	}
	switch aspectRatio {
	case 28:
		return "landscape", nil
	case 9:
		return "portrait", nil
	default:
		return "other", nil
	}
}

func processVideoForFastStart(filePath string) (string, error) {
	fastStartPath := filePath + ".processing"
	fastCmd := exec.Command("ffmpeg", "-i", filePath, "-c", "copy", "-movflags", "faststart", "-f", "mp4", fastStartPath)
	if err := fastCmd.Run(); err != nil {
		fmt.Println(err)
		return "", err
	}
	return fastStartPath, nil
}

func generatePresignedURL(s3Client *s3.Client, bucket, key string, expireTime time.Duration) (string, error) {
	preSignClient := s3.NewPresignClient(s3Client)
	objectParams := s3.GetObjectInput{
		Bucket: &bucket,
		Key:    &key,
	}
	object, err := preSignClient.PresignGetObject(context.Background(), &objectParams, s3.WithPresignExpires(expireTime))
	if err != nil {
		return "", err
	}
	return object.URL, nil
}

func (cfg *apiConfig) dbVideoToSignedVideo(video database.Video) (database.Video, error) {
	if video.VideoURL == nil {
		return video, nil
	}
	url := *video.VideoURL
	splitURL := strings.Split(url, ",")
	bucket := splitURL[0]
	key := splitURL[1]
	presignUrl, err := generatePresignedURL(cfg.s3Client, bucket, key, 5*time.Minute)
	if err != nil {
		return database.Video{}, err
	}
	video.VideoURL = &presignUrl
	return video, nil
}
