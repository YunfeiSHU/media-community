package com.example.platform.web;

import com.example.platform.contract.ApiResponse;
import com.example.platform.contract.BizException;
import com.example.platform.contract.ErrorCoded;
import com.example.platform.contract.ErrorCode;
import jakarta.validation.ConstraintViolationException;
import java.util.stream.Collectors;
import lombok.extern.slf4j.Slf4j;
import org.springframework.dao.DuplicateKeyException;
import org.springframework.http.ResponseEntity;
import org.springframework.http.converter.HttpMessageNotReadableException;
import org.springframework.validation.FieldError;
import org.springframework.web.bind.MethodArgumentNotValidException;
import org.springframework.web.bind.MissingRequestHeaderException;
import org.springframework.web.bind.MissingServletRequestParameterException;
import org.springframework.web.bind.annotation.ExceptionHandler;
import org.springframework.web.bind.annotation.RestControllerAdvice;

/**
 * 全局异常处理：把异常转换成统一的 {@link ApiResponse}。
 *
 * <p>由 {@link PlatformWebAutoConfiguration} 自动装配，业务服务不需要再写一份。
 *
 * <p>注意：未显式声明的异常会被 {@code Exception} 兜底成 500/50000，
 * 所以"客户端错误"必须逐个补处理器（参数 / 请求体 / 缺参），否则会变成假的服务端故障。
 */
@Slf4j
@RestControllerAdvice
public class GlobalExceptionHandler {

    @ExceptionHandler(BizException.class)
    public ResponseEntity<ApiResponse<Void>> handleBizException(BizException ex) {
        ErrorCoded errorCode = ex.getErrorCode();
        log.warn("业务异常: code={}, message={}", errorCode.code(), ex.getMessage());
        return ResponseEntity.status(errorCode.httpStatus())
                .body(ApiResponse.failure(errorCode.code(), ex.getMessage()));
    }

    /** @Valid 校验 RequestBody 失败 */
    @ExceptionHandler(MethodArgumentNotValidException.class)
    public ResponseEntity<ApiResponse<Void>> handleMethodArgumentNotValid(MethodArgumentNotValidException ex) {
        String message = ex.getBindingResult().getFieldErrors().stream()
                .map(this::describe)
                .collect(Collectors.joining("; "));
        log.warn("请求体参数校验失败: {}", message);
        return badRequest(message);
    }

    /** @Validated 校验 PathVariable/RequestParam 失败 */
    @ExceptionHandler(ConstraintViolationException.class)
    public ResponseEntity<ApiResponse<Void>> handleConstraintViolation(ConstraintViolationException ex) {
        String message = ex.getConstraintViolations().stream()
                .map(v -> v.getPropertyPath() + " " + v.getMessage())
                .collect(Collectors.joining("; "));
        log.warn("路径/查询参数校验失败: {}", message);
        return badRequest(message);
    }

    @ExceptionHandler(MissingServletRequestParameterException.class)
    public ResponseEntity<ApiResponse<Void>> handleMissingParameter(MissingServletRequestParameterException ex) {
        log.warn("缺少必填参数: {}", ex.getParameterName());
        return badRequest("缺少必填参数: " + ex.getParameterName());
    }

    /**
     * 缺少必填请求头（如 logout / force-logout 需要的 Authorization）→ 40101。
     *
     * <p>它不是 {@link MissingServletRequestParameterException}（那是查询参数）而是
     * {@code ServletRequestBindingException} 的子类，漏处理会被兜底成 500。
     */
    @ExceptionHandler(MissingRequestHeaderException.class)
    public ResponseEntity<ApiResponse<Void>> handleMissingHeader(MissingRequestHeaderException ex) {
        log.warn("缺少必填请求头: {}", ex.getHeaderName());
        ErrorCoded errorCode = ErrorCode.UNAUTHORIZED;
        return ResponseEntity.status(errorCode.httpStatus())
                .body(ApiResponse.failure(errorCode.code(), "缺少请求头: " + ex.getHeaderName()));
    }

    /**
     * 请求体无法反序列化（JSON 语法错误 / 字段类型不匹配 / 枚举值非法）→ 40001。
     *
     * <p>不处理的话会落到 {@code Exception} 兜底变成 500/50000，把客户端的输入错误报成服务端故障。
     */
    @ExceptionHandler(HttpMessageNotReadableException.class)
    public ResponseEntity<ApiResponse<Void>> handleMessageNotReadable(HttpMessageNotReadableException ex) {
        log.warn("请求体解析失败: {}", ex.getMessage());
        return badRequest("请求体格式不正确");
    }

    /**
     * 唯一键冲突 → 40909。
     *
     * <p>编号多由 {@code IdGenerator} 随机生成，正常不会撞；这一层是"兜底且能被前端识别"的处理，
     * 避免把 {@code DuplicateKeyException} 报成 500 让调用方无法区分"重试能成功"与"真出错了"。
     */
    @ExceptionHandler(DuplicateKeyException.class)
    public ResponseEntity<ApiResponse<Void>> handleDuplicateKey(DuplicateKeyException ex) {
        log.warn("唯一键冲突: {}", ex.getMessage());
        return status(ErrorCode.DUPLICATE_REQUEST);
    }

    @ExceptionHandler(Exception.class)
    public ResponseEntity<ApiResponse<Void>> handleUnexpectedException(Exception ex) {
        log.error("系统异常", ex);
        return status(ErrorCode.INTERNAL_ERROR);
    }

    private ResponseEntity<ApiResponse<Void>> badRequest(String message) {
        ErrorCoded errorCode = ErrorCode.INVALID_PARAM;
        return ResponseEntity.status(errorCode.httpStatus())
                .body(ApiResponse.failure(errorCode.code(), message));
    }

    private ResponseEntity<ApiResponse<Void>> status(ErrorCoded errorCode) {
        return ResponseEntity.status(errorCode.httpStatus()).body(ApiResponse.failure(errorCode));
    }

    private String describe(FieldError fieldError) {
        // 校验注解的默认 message 通常已经带上字段名（"target 不能为空"），只在没带时才补前缀，
        // 否则会出现 "target target 不能为空" 这种重复
        String message = fieldError.getDefaultMessage();
        if (message == null || message.isBlank()) {
            return fieldError.getField();
        }
        return message.startsWith(fieldError.getField() + " ") ? message : fieldError.getField() + " " + message;
    }
}
